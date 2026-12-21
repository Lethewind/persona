package upgrade

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// release-ledger.json is the append-only evidence ledger of stable release
// compatibility policies. It records only tags whose committed tree carries the
// isomorphic testdata/release-policy.json snapshot as graph nodes; every other
// stable tag is explicitly missing evidence and never becomes an edge or a
// zero-valued default. The compiled declarations in proto and db remain the
// authorities for the current policy; this ledger is the historical evidence
// and the reachability graph used to reason about multi-generation upgrades.
//
//go:embed testdata/release-ledger.json
var releaseLedgerBytes []byte

const (
	ledgerEvidenceVerified = "committed-isomorphic-release-policy-snapshot"
	ledgerRoleAnchor       = "bridge-anchor"
	ledgerRoleRelease      = "release"
	headNodeTag            = "HEAD"
)

type releaseLedger struct {
	Schema          int                 `json:"schema"`
	Description     string              `json:"description"`
	Verified        []ledgerReleaseNode `json:"verified"`
	MissingEvidence []ledgerEvidenceGap `json:"missing_evidence"`
}

type ledgerReleaseNode struct {
	Tag             string        `json:"tag"`
	Commit          string        `json:"commit"`
	Evidence        string        `json:"evidence"`
	SnapshotSHA256  string        `json:"snapshot_sha256"`
	PreflightFormat int           `json:"preflight_format"`
	BridgeRole      string        `json:"bridge_role"`
	Policy          releasePolicy `json:"policy"`
}

type ledgerEvidenceGap struct {
	Tag    string `json:"tag"`
	Reason string `json:"reason"`
}

// loadReleaseLedger decodes and fail-closes validates the embedded ledger. The
// policy objects are canonical snapshots: re-serializing a decoded node must
// reproduce the recorded tagged-file SHA-256, so a transcription or drift error
// cannot silently enter the graph.
func loadReleaseLedger() (releaseLedger, error) {
	var l releaseLedger
	dec := json.NewDecoder(bytes.NewReader(releaseLedgerBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return releaseLedger{}, fmt.Errorf("decode release ledger: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return releaseLedger{}, errors.New("release ledger must contain exactly one JSON value")
	}
	if l.Schema != 1 || len(l.Verified) == 0 {
		return releaseLedger{}, errors.New("release ledger needs schema 1 and at least one verified release")
	}

	tags := map[string]bool{}
	var prevVersion [3]int
	for i, n := range l.Verified {
		number, ok := strings.CutPrefix(n.Tag, "v")
		if !ok || !stableNumber.MatchString(number) {
			return releaseLedger{}, fmt.Errorf("ledger verified tag %q is not a stable vX.Y.Z tag", n.Tag)
		}
		if tags[n.Tag] {
			return releaseLedger{}, fmt.Errorf("duplicate ledger tag %q", n.Tag)
		}
		tags[n.Tag] = true
		ver := parseLedgerVersion(number)
		if i > 0 && !versionTripleGreater(ver, prevVersion) {
			return releaseLedger{}, fmt.Errorf("ledger verified releases must be strictly ordered: %s after %s", n.Tag, l.Verified[i-1].Tag)
		}
		prevVersion = ver
		if !commitID.MatchString(n.Commit) {
			return releaseLedger{}, fmt.Errorf("%s: commit must be a full 40-hex id", n.Tag)
		}
		if n.Evidence != ledgerEvidenceVerified {
			return releaseLedger{}, fmt.Errorf("%s: unexpected evidence kind %q", n.Tag, n.Evidence)
		}
		if len(n.SnapshotSHA256) != sha256.Size*2 || !isHex(n.SnapshotSHA256) {
			return releaseLedger{}, fmt.Errorf("%s: snapshot_sha256 must be 64 hex characters", n.Tag)
		}
		if n.PreflightFormat != preflightFormat {
			return releaseLedger{}, fmt.Errorf("%s: preflight_format must be %d", n.Tag, preflightFormat)
		}
		if n.BridgeRole != ledgerRoleAnchor && n.BridgeRole != ledgerRoleRelease {
			return releaseLedger{}, fmt.Errorf("%s: invalid bridge_role %q", n.Tag, n.BridgeRole)
		}
		p := n.Policy
		p.format = n.PreflightFormat
		if p.Schema != 1 || p.Protocol < 1 || p.MinClientProtocol < 0 || p.MinAppBuild < 0 ||
			!p.Hub.valid() || !p.Manager.valid() {
			return releaseLedger{}, fmt.Errorf("%s: invalid recorded policy", n.Tag)
		}
		if got := fmtSHA256(p.snapshot()); got != n.SnapshotSHA256 {
			return releaseLedger{}, fmt.Errorf("%s: policy snapshot sha256 %s does not match recorded %s", n.Tag, got, n.SnapshotSHA256)
		}
		if wantRole := ledgerRoleAnchor; p.RecommendedBridge == "" {
			if n.BridgeRole != wantRole {
				return releaseLedger{}, fmt.Errorf("%s: an unanchored release must carry bridge_role %q", n.Tag, wantRole)
			}
		} else if n.BridgeRole != ledgerRoleRelease {
			return releaseLedger{}, fmt.Errorf("%s: a release recommending a bridge must carry bridge_role %q", n.Tag, ledgerRoleRelease)
		}
	}
	for _, g := range l.MissingEvidence {
		number, ok := strings.CutPrefix(g.Tag, "v")
		if !ok || !stableNumber.MatchString(number) {
			return releaseLedger{}, fmt.Errorf("missing-evidence tag %q is not a stable vX.Y.Z tag", g.Tag)
		}
		if tags[g.Tag] {
			return releaseLedger{}, fmt.Errorf("%s is both verified and missing evidence", g.Tag)
		}
		tags[g.Tag] = true
		if strings.TrimSpace(g.Reason) == "" {
			return releaseLedger{}, fmt.Errorf("%s: missing-evidence entry needs a reason", g.Tag)
		}
	}
	return l, nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func fmtSHA256(b []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func parseLedgerVersion(number string) [3]int {
	var v [3]int
	parts := strings.Split(number, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		fmt.Sscanf(parts[i], "%d", &v[i])
	}
	return v
}

// LatestVerifiedReleasePolicy returns the newest ledger release that has
// complete verified evidence. It is the fail-closed baseline for a beta build
// that ships without an explicit previous_stable policy.
func LatestVerifiedReleasePolicy() (releasePolicy, string, error) {
	l, err := loadReleaseLedger()
	if err != nil {
		return releasePolicy{}, "", err
	}
	n := l.Verified[len(l.Verified)-1]
	p := n.Policy
	p.format = n.PreflightFormat
	return p, n.Tag, nil
}

// policyNode is one graph vertex: a verified historical policy or the current
// HEAD projection.
type policyNode struct {
	tag     string
	version [3]int
	policy  releasePolicy
}

// releaseGraph is a deterministic directed acyclic graph of release policies.
// An edge older->newer exists exactly when that single transition obeys the
// single-axis rule (it never raises the client floor and a database floor or
// cutover together). Maximum-window widening is a legal bridge move.
type releaseGraph struct {
	nodes []policyNode
	byTag map[string]int
	adj   [][]int
}

func buildReleaseGraph(nodes []policyNode) (*releaseGraph, error) {
	if len(nodes) == 0 {
		return nil, errors.New("release graph needs nodes")
	}
	sorted := slicesClone(nodes)
	sort.SliceStable(sorted, func(i, j int) bool {
		return versionTripleLess(sorted[i].version, sorted[j].version)
	})
	g := &releaseGraph{nodes: sorted, byTag: map[string]int{}, adj: make([][]int, len(sorted))}
	for i, n := range sorted {
		if _, dup := g.byTag[n.tag]; dup {
			return nil, fmt.Errorf("duplicate graph node %q", n.tag)
		}
		g.byTag[n.tag] = i
	}
	for i := range sorted {
		for j := i + 1; j < len(sorted); j++ {
			if versionTripleLessEqual(sorted[j].version, sorted[i].version) {
				return nil, fmt.Errorf("graph nodes must be strictly version ordered: %s before %s", sorted[i].tag, sorted[j].tag)
			}
			if legalTransition(sorted[i].policy, sorted[j].policy) {
				g.adj[i] = append(g.adj[i], j)
			}
		}
	}
	return g, nil
}

func slicesClone[T any](in []T) []T {
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func versionTripleLess(a, b [3]int) bool {
	for i := range 3 {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func versionTripleGreater(a, b [3]int) bool {
	return versionTripleLess(b, a)
}

func versionTripleLessEqual(a, b [3]int) bool {
	return !versionTripleGreater(a, b)
}

// legalTransition is the edge predicate: one release may not tighten both the
// client floor and a database floor/cutover.
func legalTransition(prev, cur releasePolicy) bool {
	return !transitionRaisesBoth(prev, cur)
}

// shortestPath runs a deterministic BFS from fromTag to toTag and returns the
// tags on the shortest path (fewest hops; ties broken by ascending version). It
// is O(V+E) and allocates only the visited/queue structures.
func (g *releaseGraph) shortestPath(fromTag, toTag string) ([]string, error) {
	src, ok := g.byTag[fromTag]
	if !ok {
		return nil, fmt.Errorf("unknown graph node %q", fromTag)
	}
	dst, ok := g.byTag[toTag]
	if !ok {
		return nil, fmt.Errorf("unknown graph node %q", toTag)
	}
	parent := make([]int, len(g.nodes))
	for i := range parent {
		parent[i] = -1
	}
	parent[src] = src
	queue := []int{src}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		if cur == dst {
			break
		}
		// Adjacency is built in ascending version order, so BFS is deterministic.
		for _, next := range g.adj[cur] {
			if parent[next] != -1 {
				continue
			}
			parent[next] = cur
			queue = append(queue, next)
		}
	}
	if parent[dst] == -1 {
		return nil, fmt.Errorf("no legal path from %s to %s", fromTag, toTag)
	}
	var path []string
	for at := dst; ; at = parent[at] {
		path = append(path, g.nodes[at].tag)
		if at == src {
			break
		}
	}
	reverseStrings(path)
	return path, nil
}

func reverseStrings(s []string) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// ReleaseLedgerReport is the result of VerifyReleaseLedger. It carries no
// exported fields: the application package reports the result through
// accessors and its JSON wire shape in MarshalJSON, so a report cannot be
// built by another package as a mutable record.
type ReleaseLedgerReport struct {
	verified      int
	missing       int
	paths         map[string][]string
	bridgeAdvance []string
}

// VerifiedCount is the number of releases with complete evidence.
func (r ReleaseLedgerReport) VerifiedCount() int { return r.verified }

// MissingEvidenceCount is the number of stable tags explicitly recorded as
// lacking a verifiable snapshot.
func (r ReleaseLedgerReport) MissingEvidenceCount() int { return r.missing }

// Paths maps each verified tag to its deterministic shortest legal path to HEAD.
func (r ReleaseLedgerReport) Paths() map[string][]string { return r.paths }

// BridgeAdvancement is the ordered recommended bridge sequence across the
// verified releases plus the current HEAD projection.
func (r ReleaseLedgerReport) BridgeAdvancement() []string { return r.bridgeAdvance }

// releaseLedgerReportWire is the JSON shape of ReleaseLedgerReport. It is a
// local wire shape, not an exported application record.
type releaseLedgerReportWire struct {
	Verified      int                 `json:"verified"`
	Missing       int                 `json:"missing_evidence"`
	Paths         map[string][]string `json:"paths"`
	BridgeAdvance []string            `json:"bridge_advancement"`
}

// MarshalJSON renders the report in its stable machine-readable shape.
func (r ReleaseLedgerReport) MarshalJSON() ([]byte, error) {
	return json.Marshal(releaseLedgerReportWire{
		Verified:      r.verified,
		Missing:       r.missing,
		Paths:         r.paths,
		BridgeAdvance: r.bridgeAdvance,
	})
}

// VerifyReleaseLedger checks the embedded evidence ledger against the compiled
// current policy and proves reachability for every complete-evidence node. It
// is the reusable gate for `personad release policy-check` and the release
// workflows.
func VerifyReleaseLedger() (ReleaseLedgerReport, error) {
	l, err := loadReleaseLedger()
	if err != nil {
		return ReleaseLedgerReport{}, err
	}
	current, err := CurrentReleasePolicy()
	if err != nil {
		return ReleaseLedgerReport{}, err
	}
	if !bytes.Equal(publishedReleasePolicy, current.snapshot()) {
		return ReleaseLedgerReport{}, errors.New("release-policy.json does not match this build")
	}

	nodes := make([]policyNode, 0, len(l.Verified)+1)
	bridgeSequence := make([]string, 0, len(l.Verified)+1)
	for _, n := range l.Verified {
		p := n.Policy
		p.format = n.PreflightFormat
		number := strings.TrimPrefix(n.Tag, "v")
		nodes = append(nodes, policyNode{tag: n.Tag, version: parseLedgerVersion(number), policy: p})
		bridgeSequence = append(bridgeSequence, p.RecommendedBridge)
	}
	nodes = append(nodes, policyNode{tag: headNodeTag, version: [3]int{99, 0, 0}, policy: current})
	bridgeSequence = append(bridgeSequence, current.RecommendedBridge)

	g, err := buildReleaseGraph(nodes)
	if err != nil {
		return ReleaseLedgerReport{}, err
	}

	report := ReleaseLedgerReport{verified: len(l.Verified), missing: len(l.MissingEvidence), paths: map[string][]string{}}
	for _, n := range l.Verified {
		path, err := g.shortestPath(n.Tag, headNodeTag)
		if err != nil {
			return report, err
		}
		// Independently re-check every edge of the returned path with the
		// transition oracle rather than trusting the adjacency construction.
		for i := 0; i+1 < len(path); i++ {
			a := g.nodes[g.byTag[path[i]]].policy
			b := g.nodes[g.byTag[path[i+1]]].policy
			if transitionRaisesBoth(a, b) {
				return report, fmt.Errorf("path %s contains a dual client+database raise on %s -> %s",
					strings.Join(path, " -> "), path[i], path[i+1])
			}
		}
		report.paths[n.Tag] = path
	}
	if err := verifyBridgeAdvancement(l, current); err != nil {
		return report, err
	}
	report.bridgeAdvance = bridgeSequence
	return report, nil
}

// verifyBridgeAdvancement pins the bridge-ordering contract: every recommended
// bridge is a syntactically valid stable anchor strictly older than the release
// that recommends it, and the pinned anchor never moves backward along the
// release sequence (a changed pin must be a strict advance).
func verifyBridgeAdvancement(l releaseLedger, current releasePolicy) error {
	ordered := slicesClone(l.Verified)
	sort.SliceStable(ordered, func(i, j int) bool {
		return versionTripleLess(parseLedgerVersion(strings.TrimPrefix(ordered[i].Tag, "v")),
			parseLedgerVersion(strings.TrimPrefix(ordered[j].Tag, "v")))
	})
	var prevAnchor [3]int
	havePrev := false
	check := func(releaseTag string, releaseVersion [3]int, bridge string) error {
		if bridge == "" {
			return nil // the anchor release itself pins no prior bridge
		}
		anchorNumber, ok := strings.CutPrefix(bridge, "v")
		if !ok || !stableNumber.MatchString(anchorNumber) {
			return fmt.Errorf("%s recommends invalid bridge %q", releaseTag, bridge)
		}
		anchorVersion := parseLedgerVersion(anchorNumber)
		if !versionTripleLess(anchorVersion, releaseVersion) {
			return fmt.Errorf("%s recommends bridge %s that is not strictly older", releaseTag, bridge)
		}
		if havePrev && versionTripleLess(anchorVersion, prevAnchor) {
			return fmt.Errorf("%s moves the recommended bridge backward to %s", releaseTag, bridge)
		}
		prevAnchor = anchorVersion
		havePrev = true
		return nil
	}
	for _, n := range ordered {
		rv := parseLedgerVersion(strings.TrimPrefix(n.Tag, "v"))
		if err := check(n.Tag, rv, n.Policy.RecommendedBridge); err != nil {
			return err
		}
	}
	// HEAD is newer than every tagged release; its own pin must not regress.
	if err := check(headNodeTag, [3]int{99, 0, 0}, current.RecommendedBridge); err != nil {
		return err
	}
	return nil
}
