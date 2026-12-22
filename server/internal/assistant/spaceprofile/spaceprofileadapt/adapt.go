package spaceprofileadapt

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

var errSupervisor = errors.New(`supervisor: a conversation id ("" for none), without spaces`)
var errListScopeSlug = errors.New("invalid space slug")
var errListScopeExcluded = errors.New("space is outside list scope")

// Record is one space profile's configuration data as plain text fields.
type Record struct {
	Domain            string
	Projects          []string
	ContextMode       string
	SupervisionPolicy string
	SupervisorID      string
	Assembly          string
	Slug              string
	DirName           string
	WorkDirRoot       string
}

// Catalog accumulates state directory names, an optional custom data directory, and registered space profiles before
// judging an agent working directory through spaceprofile.JudgeAgentWorkdir. The zero Catalog holds nothing.
type Catalog struct {
	dataDir   opt.Option[spaceprofile.DirPath]
	stateDirs []spaceprofile.StateDirName
	profiles  []spaceprofile.Profile
}

// AddStateDir records a recognized Persona state directory name (such as ".persona"); invalid names are ignored.
func (c *Catalog) AddStateDir(name string) {
	if parsed, f := outcome.Unpack(spaceprofile.ParseStateDirName(name)); f == nil {
		c.stateDirs = append(c.stateDirs, parsed)
	}
}

// SetDataDir records a computer's custom state data directory (POSIX-normalized); empty text clears it.
func (c *Catalog) SetDataDir(dir string) {
	if strings.TrimSpace(dir) == "" {
		c.dataDir = opt.None[spaceprofile.DirPath]()
		return
	}
	if parsed, f := outcome.Unpack(spaceprofile.ParseDirPath(dir)); f == nil {
		c.dataDir = opt.Some(parsed)
	}
}

// Add records one registered space profile; entries with invalid slug, dir, or workdir_root are ignored.
func (c *Catalog) Add(r Record) {
	slug, sf := outcome.Unpack(spaceprofile.ParseSlug(r.Slug))
	dir, df := outcome.Unpack(spaceprofile.ParseRelDir(r.DirName))
	root, rf := outcome.Unpack(spaceprofile.ParseWorkdirRoot(r.WorkDirRoot))
	if sf != nil || df != nil || rf != nil || slug.IsMain() {
		return
	}
	// An invalid policy must never remove directory protection.
	policy, _ := parseContext(r, r.SupervisorID)
	c.profiles = append(c.profiles, spaceprofile.NewConfiguredProfile(slug, dir, root, policy))
}

// JudgeWorkdir judges whether POSIX-normalized cwd may host an agent under the accumulated host layout.
// Empty cwd returns WorkdirVerdictAllow (required-directory checks run separately).
func (c *Catalog) JudgeWorkdir(cwd string) spaceprofile.WorkdirVerdict {
	if strings.TrimSpace(cwd) == "" {
		return spaceprofile.WorkdirVerdictAllow()
	}
	dir, f := outcome.Unpack(spaceprofile.ParseDirPath(cwd))
	if f != nil {
		return spaceprofile.WorkdirVerdictAllow()
	}
	layout := spaceprofile.NewHostLayout(c.dataDir, c.stateDirs, c.profiles)
	return spaceprofile.JudgeAgentWorkdir(dir, layout)
}

type workdirScan struct {
	owner   Record
	verdict spaceprofile.WorkdirVerdict
}

func (a *workdirScan) VisitWorkdir(owner spaceprofile.Slug, v spaceprofile.WorkdirVerdict) {
	a.owner.Slug, a.verdict = owner.Wire(), v
}

// JudgeWorkdirForCaller evaluates the requested path against this host's profiles.
func (c *Catalog) JudgeWorkdirForCaller(cwd, caller string) (Record, spaceprofile.WorkdirVerdict) {
	dir, f := outcome.Unpack(spaceprofile.ParseDirPath(cwd))
	if f != nil {
		return Record{}, spaceprofile.WorkdirVerdictAllow()
	}
	slug, f := outcome.Unpack(spaceprofile.ParseSlug(caller))
	if f != nil {
		return Record{}, spaceprofile.WorkdirVerdictRejectCrossSpace()
	}
	var a workdirScan
	spaceprofile.JudgeAgentWorkdirForCaller(dir, slug, spaceprofile.NewHostLayout(c.dataDir, c.stateDirs, c.profiles)).Accept(&a)
	return a.owner, a.verdict
}

// OwnerSpaceSlug identifies the space even for protected directories.
func (c *Catalog) OwnerSpaceSlug(cwd string) Record {
	owner, _ := c.JudgeWorkdirForCaller(cwd, "")
	return owner
}

// WithDefaultWorkdirRoot returns the caller's track configuration with the shared Space workdir root filled in.
// Returning the contract value keeps this adapter free of exported primitive results and effect pointers.
func WithDefaultWorkdirRoot(c assistantwire.TrackKindConfig) assistantwire.TrackKindConfig {
	if c.WorkDirRoot == "" {
		c.WorkDirRoot = spaceprofile.WorkdirRootDefault().Wire()
	}
	return c
}

// CheckSupervisorJSON validates the raw JSON value of a track config_override's "supervisor" field: a JSON string that
// is empty (none) or a conversation id of at most 200 bytes without whitespace.
func CheckSupervisorJSON(raw string) error {
	var id *string
	if json.Unmarshal([]byte(raw), &id) != nil || id == nil || !spaceprofile.ParseSupervisorID(*id).IsOk() {
		return errSupervisor
	}
	return nil
}

// CheckWorkdirRoot validates a configured workdir_root value (empty is valid and means the default "work").
func CheckWorkdirRoot(raw string) error {
	if _, f := outcome.Unpack(spaceprofile.ParseWorkdirRoot(raw)); f != nil {
		return errors.New("workdir_root: must be a clean relative subdirectory path (e.g. \"work\")")
	}
	return nil
}

// SlugOf parses raw as a space slug ("" for main).
func SlugOf(raw string) outcome.Of[spaceprofile.Slug, fail.Fail] {
	return outcome.Widen(spaceprofile.ParseSlug(raw))
}

// DefaultScope returns the default own-space list scope for space (falling back to main on invalid input).
func DefaultScope(space string) spaceprofile.ListScope {
	slug, f := outcome.Unpack(spaceprofile.ParseSlug(space))
	if f != nil {
		slug = spaceprofile.SlugMain()
	}
	return spaceprofile.DefaultListScope(slug)
}

// CheckListScope rejects an invalid slug or one outside scope.
func CheckListScope(scope spaceprofile.ListScope, raw string) error {
	slug, f := outcome.Unpack(SlugOf(raw))
	if f != nil {
		return errListScopeSlug
	}
	if !scope.Includes(slug) {
		return errListScopeExcluded
	}
	return nil
}

// ResolveListScope resolves a list tool's scope and optional explicit space filter for callerSpace.
func ResolveListScope(callerSpace, rawScope string, hasExplicitSpace bool, explicitSpace string) outcome.Of[spaceprofile.ListScope, fail.Fail] {
	return outcome.Then(spaceprofile.ParseSlug(callerSpace), func(caller spaceprofile.Slug) outcome.Of[spaceprofile.ListScope, spaceprofile.Fail] {
		return outcome.Map(spaceprofile.ParseScopeRequest(rawScope, hasExplicitSpace, explicitSpace), func(req spaceprofile.ScopeRequest) spaceprofile.ListScope {
			return spaceprofile.ResolveListScope(caller, req)
		})
	})
}

// ResolveListScopeJSON parses optional {"scope", "space"} fields from a list tool's JSON arguments for callerSpace.
func ResolveListScopeJSON(callerSpace, rawJSON string) outcome.Of[spaceprofile.ListScope, fail.Fail] {
	var in struct {
		Scope string  `json:"scope"`
		Space *string `json:"space"`
	}
	_ = json.Unmarshal([]byte(rawJSON), &in)
	hasSpace, sp := false, ""
	if in.Space != nil {
		hasSpace, sp = true, *in.Space
	}
	return ResolveListScope(callerSpace, in.Scope, hasSpace, sp)
}
