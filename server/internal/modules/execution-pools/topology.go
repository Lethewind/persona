package executionpools

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Execution topology (docs/assistant/execution-pools.md): organizes physical machines into network zones/groups
// and defines project placement rules that pin projects/repositories to fixed zones or machines. At dispatch time,
// project placement intersects cleanly with an execution pool's supply chain without forcing users to duplicate
// pools per project.

const (
	execTopologyKey      = "execution.topology"       // proto.ExecutionTopologyConfig
	execTopologyStateKey = "execution.topology.state" // execTopologyState
	maxTopologyZones     = 32
	maxProjectRoutes     = 128
	topoLabelLimit       = 64
	topoDescLimit        = 240
)

type execTopologyState struct {
	Revision int64     `json:"revision"`
	Updated  time.Time `json:"updated,omitempty"`
}

func (s *Service) readExecutionTopology(ctx context.Context) (proto.ExecutionTopologyConfig, execTopologyState, error) {
	var cfg proto.ExecutionTopologyConfig
	var stState execTopologyState
	if s.h.Settings() == nil {
		return cfg, stState, nil
	}
	if _, err := s.h.Setting(ctx, execTopologyKey, &cfg); err != nil {
		return cfg, stState, err
	}
	if _, err := s.h.Setting(ctx, execTopologyStateKey, &stState); err != nil {
		return cfg, stState, err
	}
	return cfg, stState, nil
}

func (s *Service) executionTopologyView(ctx context.Context) (proto.ExecutionTopologyView, error) {
	cfg, stState, err := s.readExecutionTopology(ctx)
	if err != nil {
		return proto.ExecutionTopologyView{}, err
	}
	zones := cfg.Zones
	if zones == nil {
		zones = []proto.TopologyZone{}
	}
	routes := cfg.ProjectRoutes
	if routes == nil {
		routes = []proto.ProjectRoute{}
	}
	return proto.ExecutionTopologyView{
		Revision:      stState.Revision,
		Zones:         zones,
		ProjectRoutes: routes,
	}, nil
}

func normalizeAndCheckTopology(in proto.ExecutionTopologyConfig) (proto.ExecutionTopologyConfig, error) {
	var out proto.ExecutionTopologyConfig
	if len(in.Zones) > maxTopologyZones {
		return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": "topology", "field": "zones"})
	}
	if len(in.ProjectRoutes) > maxProjectRoutes {
		return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": "topology", "field": "project_routes"})
	}

	seenZone := map[proto.TopologyZoneID]bool{}
	for _, z := range in.Zones {
		id := proto.TopologyZoneID(strings.TrimSpace(z.ID.String()))
		if !execPoolIDPattern.MatchString(id.String()) || seenZone[id] {
			return out, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
		}
		name := strings.TrimSpace(z.Name)
		if name == "" {
			name = id.String()
		}
		if len([]rune(name)) > topoLabelLimit {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "name"})
		}
		desc := strings.TrimSpace(z.Description)
		if len([]rune(desc)) > topoDescLimit {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "description"})
		}
		seenZone[id] = true
		out.Zones = append(out.Zones, proto.TopologyZone{
			ID:          id,
			Name:        name,
			Description: desc,
			Machines:    cleanUniqueStrings(z.Machines),
		})
	}
	slices.SortFunc(out.Zones, func(a, b proto.TopologyZone) int { return cmp.Compare(a.ID, b.ID) })

	seenRoute := map[proto.ProjectRouteID]bool{}
	for _, r := range in.ProjectRoutes {
		id := proto.ProjectRouteID(strings.TrimSpace(r.ID.String()))
		if !execPoolIDPattern.MatchString(id.String()) || seenRoute[id] {
			return out, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
		}
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = id.String()
		}
		if len([]rune(name)) > topoLabelLimit {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "name"})
		}
		zone := proto.TopologyZoneID(strings.TrimSpace(r.Zone.String()))
		if zone != "" && !seenZone[zone] {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "zone"})
		}
		match := strings.TrimSpace(r.Match)
		if len([]rune(match)) > topoDescLimit {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "match"})
		}
		defaultPool := proto.ExecutionPoolID(strings.TrimSpace(r.DefaultPool.String()))
		if defaultPool != "" && !validPoolID(defaultPool.String()) {
			return out, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "default_pool"})
		}
		seenRoute[id] = true
		out.ProjectRoutes = append(out.ProjectRoutes, proto.ProjectRoute{
			ID:          id,
			Name:        name,
			Match:       match,
			Zone:        zone,
			Machines:    cleanUniqueStrings(r.Machines),
			DefaultPool: defaultPool,
		})
	}
	slices.SortFunc(out.ProjectRoutes, func(a, b proto.ProjectRoute) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *Service) saveExecutionTopology(ctx context.Context, in proto.ExecutionTopologyConfig, revision *int64) (proto.ExecutionTopologyView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st := s.h.Settings()
	if st == nil {
		return proto.ExecutionTopologyView{}, errors.New("settings store is unavailable")
	}
	var stState execTopologyState
	if _, err := st.Setting(ctx, execTopologyStateKey, &stState); err != nil {
		return proto.ExecutionTopologyView{}, err
	}
	if revision != nil && *revision != stState.Revision {
		return proto.ExecutionTopologyView{}, errPoolRevision
	}
	checked, err := normalizeAndCheckTopology(in)
	if err != nil {
		return proto.ExecutionTopologyView{}, err
	}
	stState.Revision++
	stState.Updated = time.Now().UTC()

	if err := s.h.PutSettings(ctx, map[string]any{
		execTopologyKey:      checked,
		execTopologyStateKey: stState,
	}); err != nil {
		return proto.ExecutionTopologyView{}, err
	}
	zones := checked.Zones
	if zones == nil {
		zones = []proto.TopologyZone{}
	}
	routes := checked.ProjectRoutes
	if routes == nil {
		routes = []proto.ProjectRoute{}
	}
	return proto.ExecutionTopologyView{
		Revision:      stState.Revision,
		Zones:         zones,
		ProjectRoutes: routes,
	}, nil
}

// resolveProjectPlacement finds a project placement rule matching projectOrPath (exact ID/name first, then path/match
// segment-bounded match) and expands its bound zone and explicit machines into a deduplicated allowed machine list.
func (s *Service) resolveProjectPlacement(ctx context.Context, projectOrPath string) (*proto.ProjectRoute, []string) {
	needle := strings.ToLower(strings.TrimSpace(projectOrPath))
	if needle == "" {
		return nil, nil
	}
	cfg, _, err := s.readExecutionTopology(ctx)
	if err != nil || len(cfg.ProjectRoutes) == 0 {
		return nil, nil
	}
	var matched *proto.ProjectRoute
	for i := range cfg.ProjectRoutes {
		r := &cfg.ProjectRoutes[i]
		if strings.ToLower(r.ID.String()) == needle || strings.ToLower(r.Name) == needle {
			matched = r
			break
		}
	}
	if matched == nil {
		normNeedle := normalizeProjectPath(needle)
		bestLen := 0
		if isProjectPath(normNeedle) {
			for i := range cfg.ProjectRoutes {
				r := &cfg.ProjectRoutes[i]
				pattern := normalizeProjectPath(cmp.Or(r.Match, r.ID.String()))
				if len(pattern) > bestLen && projectPathMatchesPattern(normNeedle, pattern) {
					matched = r
					bestLen = len(pattern)
				}
			}
		} else {
			for i := range cfg.ProjectRoutes {
				r := &cfg.ProjectRoutes[i]
				candidates := []string{strings.ToLower(strings.TrimSpace(cmp.Or(r.Match, r.ID.String())))}
				if name := strings.ToLower(strings.TrimSpace(r.Name)); name != "" {
					candidates = append(candidates, name)
				}
				for _, pattern := range candidates {
					if !isProjectPath(pattern) && len(pattern) > bestLen && projectNameMatchesPattern(needle, pattern) {
						matched = r
						bestLen = len(pattern)
					}
				}
			}
		}
	}
	if matched == nil {
		return nil, nil
	}
	var allowed []string
	if matched.Zone != "" {
		for _, z := range cfg.Zones {
			if z.ID == matched.Zone {
				allowed = append(allowed, z.Machines...)
				break
			}
		}
	}
	allowed = append(allowed, matched.Machines...)
	return matched, cleanUniqueStrings(allowed)
}

func normalizeProjectPath(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "\\", "/")
	for len(s) > 1 && strings.HasSuffix(s, "/") {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 2 && 'a' <= s[0] && s[0] <= 'z' && s[1] == ':' && (len(s) == 2 || s[2] == '/')
}

func isWindowsDriveColon(s string, idx int) bool {
	return idx == 1 && len(s) >= 2 && 'a' <= s[0] && s[0] <= 'z' && s[1] == ':'
}

func isProjectPath(normalized string) bool {
	return strings.Contains(normalized, "/") || hasWindowsDrivePrefix(normalized)
}

func isProjectNameIdentByte(b byte) bool {
	return ('a' <= b && b <= 'z') || ('0' <= b && b <= '9') || b == '-' || b == '_'
}

func projectNameMatchesPattern(needle, pattern string) bool {
	if needle == "" || pattern == "" {
		return false
	}
	for offset := 0; offset <= len(needle)-len(pattern); {
		idx := strings.Index(needle[offset:], pattern)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(pattern)
		beforeOK := start == 0 || !isProjectNameIdentByte(needle[start-1])
		afterOK := end == len(needle) || !isProjectNameIdentByte(needle[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func projectPathMatchesPattern(needle, pattern string) bool {
	if needle == "" || pattern == "" {
		return false
	}
	if pattern == "/" {
		return strings.HasPrefix(needle, "/") || hasWindowsDrivePrefix(needle)
	}
	for offset := 0; offset <= len(needle)-len(pattern); {
		idx := strings.Index(needle[offset:], pattern)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(pattern)
		beforeOK := start == 0 || pattern[0] == '/' || needle[start-1] == '/' || isWindowsDriveColon(needle, start-1)
		afterOK := end == len(needle) || needle[end] == '/'
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func intersectMachineLists(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	bSet := make(map[string]bool, len(b))
	for _, m := range b {
		bSet[m] = true
	}
	var out []string
	for _, m := range a {
		if bSet[m] {
			out = append(out, m)
		}
	}
	return out
}
