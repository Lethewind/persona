package upgrade

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// The tagged snapshot is a projection. Only the compiled declaration supplies
// the preflight format, which is checked for the candidate, never inferred for N-1.
//
//go:embed testdata/release-policy.json
var publishedReleasePolicy []byte

type releasePolicy struct {
	Schema            int          `json:"schema"`
	Protocol          int          `json:"protocol"`
	MinClientProtocol int          `json:"min_client_protocol"`
	MinAppBuild       int          `json:"min_app_build"`
	Hub               releaseTrack `json:"hub"`
	Manager           releaseTrack `json:"manager"`
	RecommendedBridge string       `json:"recommended_bridge"`
	format            int
}

type releaseTrack struct {
	Read  [2]int64 `json:"read"`
	Write [2]int64 `json:"write"`
	From  int64    `json:"from"`
}

func trackPolicy(track db.MigrationTrack, from int64) releaseTrack {
	p := db.CurrentCompatibility(track)
	return releaseTrack{Read: [2]int64{p.Read.Min, p.Read.Max}, Write: [2]int64{p.Write.Min, p.Write.Max}, From: from}
}

// CurrentReleasePolicy derives both tracks from the same declaration published in latest.json.
func CurrentReleasePolicy() (releasePolicy, error) {
	raw, err := PublishedHubPolicy()
	if err != nil {
		return releasePolicy{}, err
	}
	p, err := ParseHubPolicy(raw)
	if err != nil {
		return releasePolicy{}, err
	}
	hub, manager := p.MigrationGenerations()
	return releasePolicy{
		Schema: 1, Protocol: proto.Protocol, MinClientProtocol: proto.MinClientProtocol, MinAppBuild: proto.MinAppBuild,
		Hub: trackPolicy(db.HubMigrationTrack(), hub), Manager: trackPolicy(db.ManagerMigrationTrack(), manager),
		RecommendedBridge: recommendedBridgeVersion, format: p.rules.Format,
	}, nil
}

func (p releasePolicy) snapshot() []byte {
	data, _ := json.MarshalIndent(p, "", "  ")
	return append(data, '\n')
}

func (p releaseTrack) valid() bool {
	return p.Read[0] >= db.BaselineGeneration && p.Read[0] <= p.Read[1] &&
		p.Write[0] >= db.BaselineGeneration && p.Write[0] <= p.Write[1] && p.From >= 0
}

func (p releaseTrack) raisedSince(old releaseTrack) bool {
	// From is the last predecessor. Zero withdraws the declaration, and
	// every positive value targets From+1, independently of registered steps.
	return p.Read[0] > old.Read[0] || p.Write[0] > old.Write[0] || p.From > old.From
}

func (p releaseTrack) needsBridge() bool {
	return p.Read[0] > db.BaselineGeneration || p.Write[0] > db.BaselineGeneration || p.From > 0
}

// clientFloorRaised reports a tightening of the client compatibility floor.
func clientFloorRaised(previous, current releasePolicy) bool {
	return current.MinClientProtocol > previous.MinClientProtocol || current.MinAppBuild > previous.MinAppBuild
}

// databaseFloorRaised reports a tightening of either database track's read/write
// minimum or its cutover predecessor. Widening a maximum window is deliberately
// not a raise: that is the forward-compatible move a bridge release makes.
func databaseFloorRaised(previous, current releasePolicy) bool {
	return current.Hub.raisedSince(previous.Hub) || current.Manager.raisedSince(previous.Manager)
}

// transitionRaisesBoth is the single-axis iron rule: one release must never
// tighten a client floor and a database floor/cutover together.
func transitionRaisesBoth(previous, current releasePolicy) bool {
	return clientFloorRaised(previous, current) && databaseFloorRaised(previous, current)
}

// windowPreservedSince reports whether current still serves every database
// generation the source track served: its read/write minimum cannot rise and
// its maximum cannot fall. Widening the maximum is the forward-compatible move
// a bridge release carries; shrinking it would drop support the bridge exists
// to preserve.
func (t releaseTrack) windowPreservedSince(old releaseTrack) bool {
	return t.Read[0] <= old.Read[0] && t.Write[0] <= old.Write[0] &&
		t.Read[1] >= old.Read[1] && t.Write[1] >= old.Write[1]
}

// bridgeAnchorSafe judges whether current may be published as the self-bridge
// waypoint after the verified source stable previous. It is relation-based
// rather than a fingerprint of one historical release, so it supports a future
// MinClientProtocol 2 -> 3 or database generation 2 -> 3 bridge: the bridge
// keeps the source's client floor (the fleet the source represents can adopt
// it), keeps every database generation the source covered, and carries no
// active cutover. The pre-2 fleet is served by the earlier verified anchor
// (v0.20.0) through the recommended-bridge chain, not by this later bridge.
func bridgeAnchorSafe(previous, current releasePolicy) bool {
	return current.format == preflightFormat &&
		!clientFloorRaised(previous, current) &&
		// A self-bridge introduces no controlled switch on either track. The
		// cutover activation belongs to the later bridge=required release; an
		// anchor that retains From>0 would make the old program unable to adopt
		// it even when From did not increase relative to previous.
		current.Hub.From == 0 && current.Manager.From == 0 &&
		current.Hub.windowPreservedSince(previous.Hub) &&
		current.Manager.windowPreservedSince(previous.Manager)
}

type releasePlan struct {
	Schema         int             `json:"schema"`
	Version        string          `json:"version"`
	Channel        string          `json:"channel"`
	Tag            string          `json:"tag"`
	Commit         string          `json:"commit"`
	Build          int64           `json:"build"`
	Bridge         string          `json:"bridge"`
	PreviousStable *stableBaseline `json:"previous_stable"`
}

type stableBaseline struct {
	Tag    string `json:"tag"`
	Commit string `json:"commit"`
	Policy string `json:"policy"`
	SHA256 string `json:"sha256"`
}

// Only a validated plan can supply the tag used in the installation command.
type releaseIntent struct {
	releasePlan
	bridgeTag string
}

const releaseNumber = `(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)`

var (
	stableNumber = lazyre.New("^" + releaseNumber + "$")
	betaNumber   = lazyre.New("^" + releaseNumber + `-beta\.[1-9][0-9]*$`)
	commitID     = lazyre.New(`^[0-9a-f]{40}$`)
)

// The publisher selects the verified stable tag and commit. Check the pinned
// bytes here, including zero-valued fields that an incomplete JSON object omits.
func (b stableBaseline) read(dir, version string) (*releasePolicy, error) {
	number, ok := strings.CutPrefix(b.Tag, "v")
	if !ok || !stableNumber.MatchString(number) || !update.NewerVersion(version, number) || !commitID.MatchString(b.Commit) {
		return nil, errors.New("previous_stable needs an earlier stable tag and its full commit")
	}
	path := b.Policy
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read previous stable policy: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != b.SHA256 {
		return nil, errors.New("previous stable policy SHA-256 mismatch")
	}
	var p releasePolicy
	if err := json.Unmarshal(raw, &p); err != nil || !bytes.Equal(raw, p.snapshot()) {
		return nil, errors.New("previous stable policy is not a canonical snapshot")
	}
	return &p, nil
}

// LoadReleasePlan checks the same policy evidence for manifest creation and verification.
func LoadReleasePlan(path, commit string, build int64) (releaseIntent, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return releaseIntent{}, err
	}
	var plan releasePlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return releaseIntent{}, fmt.Errorf("decode release plan: %w", err)
	}
	if plan.Schema != 1 || (plan.Tag != "" && plan.Tag != "v"+plan.Version) {
		return releaseIntent{}, errors.New("invalid release plan schema or tag")
	}
	if (plan.Commit != "" && plan.Commit != commit) || (plan.Build != 0 && plan.Build != build) {
		return releaseIntent{}, errors.New("release plan does not match the commit or build")
	}
	current, err := CurrentReleasePolicy()
	if err != nil {
		return releaseIntent{}, err
	}
	if !bytes.Equal(publishedReleasePolicy, current.snapshot()) {
		return releaseIntent{}, errors.New("release-policy.json does not match this build")
	}
	var previous *releasePolicy
	if plan.PreviousStable != nil {
		previous, err = plan.PreviousStable.read(filepath.Dir(path), plan.Version)
		if err != nil {
			return releaseIntent{}, err
		}
	}
	return ValidateReleaseTransition(previous, current, plan)
}

// ValidateReleaseTransition separates changes since the last stable release
// from the continuing obligation to guide users who skipped that release.
func ValidateReleaseTransition(previous *releasePolicy, current releasePolicy, intent releasePlan) (releaseIntent, error) {
	stable := intent.Channel == update.ChannelStable && stableNumber.MatchString(intent.Version)
	beta := intent.Channel == update.ChannelBeta && betaNumber.MatchString(intent.Version)
	if !stable && !beta {
		return releaseIntent{}, errors.New("release plan version and channel disagree")
	}
	if stable && previous == nil {
		return releaseIntent{}, errors.New("stable release requires a verified previous_stable policy")
	}
	// A beta cut from main has no per-plan previous_stable file, but it still
	// must obey the single-axis rule. Anchor the check to the newest release
	// with complete ledger evidence instead of skipping it when previous is nil.
	baseline := previous
	if baseline == nil && beta {
		ledgerPolicy, _, err := LatestVerifiedReleasePolicy()
		if err != nil {
			return releaseIntent{}, fmt.Errorf("beta transition needs the verified release ledger: %w", err)
		}
		baseline = &ledgerPolicy
	}
	if baseline != nil {
		if baseline.Schema != 1 || baseline.Protocol < 1 || baseline.MinClientProtocol < 0 || baseline.MinAppBuild < 0 ||
			!baseline.Hub.valid() || !baseline.Manager.valid() {
			return releaseIntent{}, errors.New("invalid previous stable policy")
		}
		if transitionRaisesBoth(*baseline, current) {
			return releaseIntent{}, errors.New("cannot raise client and database requirements in the same release")
		}
	}

	result := releaseIntent{releasePlan: intent}
	switch intent.Bridge {
	case "none":
		if current.MinClientProtocol > 0 || current.MinAppBuild > 0 || current.Hub.needsBridge() || current.Manager.needsBridge() {
			return releaseIntent{}, errors.New("breaking release requires bridge instructions")
		}
	case "self":
		if !stable || previous == nil || !bridgeAnchorSafe(*previous, current) {
			return releaseIntent{}, errors.New("only a stable release with the safe compatibility windows can be a bridge")
		}
		result.bridgeTag = "v" + intent.Version
	case "required":
		anchor := strings.TrimPrefix(current.RecommendedBridge, "v")
		if !validBridgeVersion(current.RecommendedBridge) || !stableNumber.MatchString(anchor) || !update.NewerVersion(intent.Version, anchor) {
			return releaseIntent{}, errors.New("required bridge must be a verified stable version earlier than this release")
		}
		result.bridgeTag = "v" + anchor
	default:
		return releaseIntent{}, errors.New("release plan bridge must be none, self or required")
	}
	return result, nil
}

const (
	bridgeEnglish  = "Using a version older than "
	bridgeChinese  = "当前版本低于 " // i18n-ignore
	bridgeDownload = "bridge=https://github.com/nwverse/persona/releases/download/"
)

// This bilingual release artifact also reaches older apps without localization support.
func bridgeOpening(tag string) string {
	return fmt.Sprintf(bridgeEnglish+"%[1]s? Update Persona to %[1]s first. Or copy the command below and run it on the computer that runs Persona. It keeps your data and restarts Persona. Once you can open Persona again, check for updates to finish.\n\n"+
		bridgeChinese+"%[1]s？ 请先将 Persona 更新到 %[1]s。也可以直接复制下面的命令，在运行 Persona 的电脑上执行。它会保留你的数据并重启 Persona。重新打开后，再检查一次更新即可。\n\n"+ // i18n-ignore
		bridgeDownload+`%[1]s && curl -fsSL "$bridge/install.sh" | PERSONA_DL="$bridge" sh -s -- --hub`, tag)
}

// RenderReleaseNotes takes just the changelog, including when signing a rebuild.
func RenderReleaseNotes(intent releaseIntent, userNotes string) (string, error) {
	notes := userNotes
	if intent.bridgeTag != "" {
		notes = bridgeOpening(intent.bridgeTag)
		if userNotes != "" {
			notes += "\n\n" + userNotes
		}
	}
	if err := VerifyReleaseNotes(intent, notes); err != nil {
		return "", err
	}
	return notes, nil
}

// VerifyReleaseNotes requires the complete opening and its own command line.
func VerifyReleaseNotes(intent releaseIntent, notes string) error {
	if intent.bridgeTag != "" {
		rest, ok := strings.CutPrefix(notes, bridgeOpening(intent.bridgeTag))
		if !ok || (rest != "" && !strings.HasPrefix(rest, "\n\n")) {
			return fmt.Errorf("release notes must start with the bilingual instructions for %s", intent.bridgeTag)
		}
		lower := strings.ToLower(notes)
		for _, word := range []string{"generation", "cutoff", "preflight", "postgres", "vx.y.z", "{version}"} {
			if strings.Contains(lower, word) {
				return fmt.Errorf("bridge notes contain technical language or a placeholder: %s", word)
			}
		}
		notes = rest
	}
	if strings.Contains(notes, bridgeEnglish) || strings.Contains(notes, bridgeChinese) || strings.Contains(notes, bridgeDownload) {
		return errors.New("unexpected bridge instructions in the changelog")
	}
	return nil
}

// ProjectReleaseNotesForHub hides the leading bilingual bridge opening from a Hub's local update view once that
// Hub no longer needs it. The published latest.json and GitHub release notes keep the opening unchanged for older
// Hubs; this only projects the view. The opening is matched with the same bridgeOpening template the publisher
// renders, so the wording stays single-sourced. The notes are returned untouched unless the opening is present,
// the running Hub is a release version at or above recommendedBridgeVersion, and the Hub is not in a bridge
// hard-block state. Unparseable or development versions fail closed and keep the full instructions.
func ProjectReleaseNotesForHub(notes, currentVersion string, bridgeBlocked bool) string {
	if bridgeBlocked || !update.AtLeastVersion(currentVersion, recommendedBridgeVersion) {
		return notes
	}
	opening := bridgeOpening(recommendedBridgeVersion)
	rest, ok := strings.CutPrefix(notes, opening)
	if !ok {
		return notes
	}
	return strings.TrimPrefix(rest, "\n\n")
}
