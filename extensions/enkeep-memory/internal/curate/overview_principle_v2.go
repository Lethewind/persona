package curate

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	// OverviewPrincipleV2Off keeps weekly and monthly overview prompts, schemas,
	// and outputs byte-for-byte identical to the baseline path.
	OverviewPrincipleV2Off = "off"
	// OverviewPrincipleV2Shadow keeps live overview state and session exits
	// unchanged while running v2 dual-lane principle/contract synthesis, three
	// anti-degradation guards, the sub-situation gate, and read-only holdout
	// readiness telemetry on a minimal scratch clone, appending content-free
	// summaries to overview-principle-v2-shadow.jsonl.
	OverviewPrincipleV2Shadow = "shadow"
	// OverviewPrincipleV2Env overrides Config.OverviewPrincipleV2 when non-empty.
	OverviewPrincipleV2Env = "ENKEEP_OVERVIEW_PRINCIPLE_V2"
)

// ParseOverviewPrincipleV2 validates raw into "off" or "shadow". Any other
// value (including "on") is treated as a configuration error, falls back to
// OverviewPrincipleV2Off, and returns a non-nil error.
func ParseOverviewPrincipleV2(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "", OverviewPrincipleV2Off:
		return OverviewPrincipleV2Off, nil
	case OverviewPrincipleV2Shadow:
		return OverviewPrincipleV2Shadow, nil
	default:
		return OverviewPrincipleV2Off, fmt.Errorf("invalid overview_principle_v2 %q: want off or shadow; falling back to off", trimmed)
	}
}

// ResolveOverviewPrincipleV2 returns the effective mode ("off" or "shadow"),
// its source ("env", "config", or "default"), and any configuration error that
// caused a fallback to "off".
func (c Config) ResolveOverviewPrincipleV2() (mode, source string, err error) {
	if env := strings.TrimSpace(os.Getenv(OverviewPrincipleV2Env)); env != "" {
		m, perr := ParseOverviewPrincipleV2(env)
		return m, "env", perr
	}
	if strings.TrimSpace(c.OverviewPrincipleV2) == "" {
		if c.OverviewPrincipleV2Error != "" {
			return OverviewPrincipleV2Off, "config", errors.New(c.OverviewPrincipleV2Error)
		}
		return OverviewPrincipleV2Off, "default", nil
	}
	m, perr := ParseOverviewPrincipleV2(c.OverviewPrincipleV2)
	if perr != nil {
		return m, "config", perr
	}
	if c.OverviewPrincipleV2Error != "" {
		return OverviewPrincipleV2Off, "config", errors.New(c.OverviewPrincipleV2Error)
	}
	return m, "config", nil
}

// OverviewPrincipleV2Mode returns the effective overview_principle_v2 mode
// ("off" or "shadow"), honoring ENKEEP_OVERVIEW_PRINCIPLE_V2 over Config.
// Invalid values fall back to "off".
func (c Config) OverviewPrincipleV2Mode() string {
	m, _, _ := c.ResolveOverviewPrincipleV2()
	return m
}
