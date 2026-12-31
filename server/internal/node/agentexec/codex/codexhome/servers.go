package codexhome

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// RegistryEndpoint matches a saved control URL to its already resolved home.
// Resolve only the home. SocketPath and PrivateSocket must see the original control
// directory and socket, including any symlink Codex installed there.
func RegistryEndpoint(home, endpoint string) string {
	path, ok := strings.CutPrefix(endpoint, "unix://")
	if !ok || !filepath.IsAbs(path) || endpoint == ControlEndpoint(home) {
		return endpoint
	}
	root := filepath.Dir(filepath.Dir(path))
	if endpoint != ControlEndpoint(root) {
		return endpoint
	}
	if u, err := url.Parse(endpoint); err != nil || u.Path != path {
		return endpoint
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved == home {
		return ControlEndpoint(home)
	}
	return endpoint
}

// CanonicalServers resolves homes and control URLs without changing the hub's inventory.
func CanonicalServers(servers []proto.CodexServer, base string, realPath func(string) string) []proto.CodexServer {
	out := slices.Clone(servers)
	for i, s := range servers {
		out[i].Home = CanonicalHome(s.Home, base, realPath)
		out[i].Endpoint = RegistryEndpoint(out[i].Home, s.Endpoint)
	}
	return out
}

// RegisterServer updates a configured instance by ID and remembers its home.
func RegisterServer(cfg *proto.CodexConfig, s proto.CodexServer) {
	i := slices.IndexFunc(cfg.Servers, func(v proto.CodexServer) bool { return v.ID == s.ID })
	if i >= 0 {
		cfg.Servers[i] = s
	} else {
		cfg.Servers = append(cfg.Servers, s)
	}
	if !slices.Contains(cfg.Homes, s.Home) {
		cfg.Homes = append(cfg.Homes, s.Home)
	}
}

// DiscoverServer adds a route only when neither configuration nor an earlier scan recorded it.
func DiscoverServer(cfg *proto.CodexConfig, home, endpoint string) bool {
	if endpoint == "" || slices.ContainsFunc(cfg.Servers, func(s proto.CodexServer) bool {
		return s.Home == home && s.Endpoint == endpoint
	}) {
		return false
	}
	id := discoveredServerID(home, endpoint)
	cfg.Servers = append(cfg.Servers, proto.CodexServer{ID: id, Home: home, Endpoint: endpoint})
	return true
}

func discoveredServerID(home, endpoint string) string {
	sum := sha256.Sum256([]byte(home + "\x00" + endpoint))
	return "discovered-" + hex.EncodeToString(sum[:12])
}

// DiscoveredControlServer identifies automatic entries for the standard control socket.
func DiscoveredControlServer(s proto.CodexServer) bool {
	return s.Name == "" && strings.HasPrefix(s.ID, "discovered-") && s.Endpoint == ControlEndpoint(s.Home)
}

// MergeControlServers reconciles joins and returns the IDs of superseded discoveries.
// Keep the first discovery unless a single explicit ID owns that control socket.
func MergeControlServers(cfg *proto.CodexConfig) []string {
	owners := map[string]proto.CodexServer{}
	registered := map[string]bool{}
	for _, s := range cfg.Servers {
		registered[s.ID] = true
		if s.Endpoint != ControlEndpoint(s.Home) {
			continue
		}
		old, found := owners[s.Home]
		switch {
		case !found:
			owners[s.Home] = s
		case DiscoveredControlServer(s):
			continue
		case DiscoveredControlServer(old):
			owners[s.Home] = s
		default:
			owners[s.Home] = proto.CodexServer{} // several explicit IDs: do not redirect joins
		}
	}
	replaced := map[string]string{}
	var retired []string
	cfg.Servers = slices.DeleteFunc(cfg.Servers, func(s proto.CodexServer) bool {
		keep := owners[s.Home].ID
		if keep == "" || keep == s.ID || !DiscoveredControlServer(s) {
			return false
		}
		replaced[s.ID] = keep
		retired = append(retired, s.ID)
		return true
	})
	// A repeated configuration can still name the local discovery in Joined
	// without sending its server entry again. Only its exact generated ID matches.
	for home, s := range owners {
		if s.ID != "" {
			if id := discoveredServerID(home, s.Endpoint); !registered[id] {
				replaced[id] = s.ID
			}
		}
	}
	for id, instance := range cfg.Joined {
		if keep := replaced[instance]; keep != "" {
			cfg.Joined[id] = keep
		}
	}
	return retired
}
