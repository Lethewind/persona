package admissionline

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// MaxManifestRequiredCLIs bounds how many CLI requirements one placement request may declare.
	MaxManifestRequiredCLIs = 16
	maxRepoOriginRunes      = 256
	maxSkillFingerprintLen  = 128
)

// NormalizeManifestConstraints validates and normalizes optional declarative manifest constraints
// shared by task_plan placement_constraints and POST /api/v1/assistant/placement/recommend.
func NormalizeManifestConstraints(clis []string, repoOrigin, egressClass, skillFP string, maxCLIs, maxTagRunes int) ([]string, string, string, string, error) {
	if maxCLIs <= 0 {
		maxCLIs = MaxManifestRequiredCLIs
	}
	if maxTagRunes <= 0 {
		maxTagRunes = MaxCapabilityTagRunes
	}
	if len(clis) > maxCLIs {
		return nil, "", "", "", fmt.Errorf("required_clis accepts at most %d items", maxCLIs)
	}
	var outCLIs []string
	if len(clis) > 0 {
		seen := make(map[string]bool, len(clis))
		for _, raw := range clis {
			v := strings.ToLower(strings.TrimSpace(raw))
			if v == "" {
				continue
			}
			if utf8.RuneCountInString(v) > maxTagRunes {
				return nil, "", "", "", fmt.Errorf("required_clis entry exceeds %d characters", maxTagRunes)
			}
			name, minVer, hasVer := strings.Cut(v, ">=")
			name = strings.TrimSpace(name)
			if !validManifestSlug(name) {
				return nil, "", "", "", fmt.Errorf("required_clis entry %q has an invalid CLI name", raw)
			}
			if hasVer {
				minVer = strings.TrimSpace(minVer)
				if !validDottedVersion(minVer) {
					return nil, "", "", "", fmt.Errorf("required_clis entry %q has an invalid minimum version", raw)
				}
				v = name + ">=" + minVer
			} else {
				v = name
			}
			if !seen[v] {
				seen[v] = true
				outCLIs = append(outCLIs, v)
			}
		}
	}

	outRepo := strings.ToLower(strings.TrimSpace(repoOrigin))
	outRepo = strings.TrimRight(outRepo, "/")
	outRepo = strings.TrimSuffix(outRepo, ".git")
	outRepo = strings.TrimRight(outRepo, "/")
	if outRepo != "" {
		if utf8.RuneCountInString(outRepo) > maxRepoOriginRunes {
			return nil, "", "", "", fmt.Errorf("required_repo_origin exceeds %d characters", maxRepoOriginRunes)
		}
		if strings.ContainsAny(outRepo, " \t\r\n?#\\\x00") || strings.Contains(outRepo, "://") || strings.Contains(outRepo, "@") {
			return nil, "", "", "", fmt.Errorf("required_repo_origin %q must be a canonical credential-free host/path", repoOrigin)
		}
		if !strings.Contains(outRepo, "/") {
			return nil, "", "", "", fmt.Errorf("required_repo_origin %q must include host and repository path", repoOrigin)
		}
	}

	outEgress := strings.ToLower(strings.TrimSpace(egressClass))
	if outEgress != "" {
		if utf8.RuneCountInString(outEgress) > maxTagRunes || !validManifestSlug(outEgress) {
			return nil, "", "", "", fmt.Errorf("required_egress_class %q is invalid", egressClass)
		}
	}

	outSkill := strings.ToLower(strings.TrimSpace(skillFP))
	if outSkill != "" {
		if utf8.RuneCountInString(outSkill) > maxSkillFingerprintLen || !validManifestSlug(outSkill) {
			return nil, "", "", "", fmt.Errorf("required_skill_fingerprint %q is invalid", skillFP)
		}
	}
	return outCLIs, outRepo, outEgress, outSkill, nil
}

func validManifestSlug(s string) bool {
	if s == "" || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func validDottedVersion(s string) bool {
	if s == "" {
		return false
	}
	parts := strings.Split(s, ".")
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

// NormalizePlacementConstraints validates and normalizes all optional placement_constraints on a planned task.
func NormalizePlacementConstraints(
	c *assistantwire.PlacementConstraints,
	maxCaps, maxCandidates, maxTagRunes int,
	resolveMachine func(string) string,
) (*assistantwire.PlacementConstraints, error) {
	if c == nil {
		return nil, nil
	}
	osName, workload, caps, err := NormalizePlatformConstraints(c.OS, c.Workload, c.Capabilities, maxCaps, maxTagRunes)
	if err != nil {
		return nil, err
	}
	candidates, err := NormalizeCandidateMachines(c.CandidateMachines, maxCandidates, resolveMachine)
	if err != nil {
		return nil, err
	}
	reqCLIs, reqRepo, reqEgress, reqSkill, err := NormalizeManifestConstraints(
		c.RequiredCLIs, c.RequiredRepoOrigin, c.RequiredEgressClass, c.RequiredSkillFingerprint,
		MaxManifestRequiredCLIs, maxTagRunes,
	)
	if err != nil {
		return nil, err
	}
	return &assistantwire.PlacementConstraints{
		OS:                       osName,
		RequireHub:               c.RequireHub,
		Workload:                 workload,
		Capabilities:             caps,
		CandidateMachines:        candidates,
		RequiredCLIs:             reqCLIs,
		RequiredRepoOrigin:       reqRepo,
		RequiredEgressClass:      reqEgress,
		RequiredSkillFingerprint: reqSkill,
	}, nil
}

// CheckPlacementHardConstraints verifies the pure kernel-enforced placement constraints (space pinning, hub exclusion,
// candidate list, dedicated capability isolation, and OS/platform tags) for one candidate computer.
func CheckPlacementHardConstraints(
	spaceFixed bool,
	taskMachine, machineID, machineName, osName, arch string,
	isHub, allowHubFallback bool,
	cfg assistantwire.AdmissionSettings,
	canonical func(string) string,
	c *assistantwire.PlacementConstraints,
) (string, i18n.Args, error) {
	if canonical == nil {
		canonical = func(id string) string { return id }
	}
	if spaceFixed && (taskMachine == "" || canonical(machineID) != canonical(taskMachine)) {
		return "space_host_fixed", nil, errors.New("a Space workspace cannot move to another computer")
	}
	requireHub := c != nil && c.RequireHub
	if !requireHub && isHub && !allowHubFallback {
		return "hub_excluded", nil, errors.New("automatic placement excludes the hub computer unless require_hub is true")
	}
	if requireHub && !isHub {
		return "hub_required", nil, errors.New("placement_constraints.require_hub requires the hub computer")
	}
	label := strings.TrimSpace(machineName)
	if label == "" {
		label = machineID
	}
	if c != nil && len(c.CandidateMachines) > 0 && !MatchesCandidateMachine(c.CandidateMachines, machineID, machineName, canonical) {
		return "not_candidate", nil, fmt.Errorf("computer %q is not in placement_constraints.candidate_machines", label)
	}
	if key, args, err := CheckTaskDedicatedMachine(label, cfg, machineID, canonical, c); err != nil {
		return key, args, err
	}
	if c != nil {
		return CheckPlatformConstraints(label, osName, arch, isHub, c.OS, c.Capabilities)
	}
	return "", nil, nil
}
