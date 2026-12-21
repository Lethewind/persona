package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type componentInfo = extwire.ComponentDeclaration

func (h *Hub) componentHello(ctx context.Context, c *busConn, params json.RawMessage) (any, error) {
	info := componentInfo{Prefixes: []string{}, WSEvents: []string{}, Capabilities: []string{}, UIEntries: []extwire.ComponentUIEntry{}}
	if err := json.Unmarshal(params, &info); err != nil {
		return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	id := string(info.ID)
	if id != c.ident.ID {
		return c.refuse(h, fmt.Errorf("manager.hello says %q but the token is %q's", clip(id, 64), c.ident.ID))
	}
	if field := h.cfg.fixedManagerRole(id); field != "" {
		return nil, &rpc.Error{Code: bus.CodeWrongIdentity, Message: fmt.Sprintf("%s requires a manager identity", field)}
	}
	if len(info.Prefixes) > 0 {
		extAPIs := h.extReport().APIs
		seen := make(map[string]bool, len(info.Prefixes))
		for _, prefix := range info.Prefixes {
			switch {
			case prefix == "" || prefix == "." || prefix == ".." || url.PathEscape(prefix) != prefix:
				return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: fmt.Sprintf("invalid component prefix %q", clip(prefix, 64))}
			case seen[prefix] || h.componentPrefixReserved(prefix) || slices.ContainsFunc(extAPIs, func(api extwire.APIPrefix) bool { return api.Prefix == prefix }):
				return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: fmt.Sprintf("component prefix %q is already claimed", clip(prefix, 64))}
			}
			seen[prefix] = true
		}
	}
	if err := h.busAccept(ctx, c, busPresence{component: &info}); err != nil {
		return nil, err
	}
	return map[string]any{"name": c.ident.Name, "role": c.ident.Role, "bus_epoch": c.busEpoch.Load()}, nil
}

func (h *Hub) componentPrefixReserved(prefix string) bool {
	// These namespaces have routes outside the API mux or below its prefix probes.
	switch prefix {
	case "admin", "app", "auth", "bus", "health", "hub", "phone", "push", "ready", "settings", "sharing":
		return true
	}
	return h.apiMux != nil && muxOwnsPrefix(h.apiMux, prefix)
}

func (h *Hub) componentOwner(prefix string) string {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	return h.componentOwnerLocked(prefix)
}

func (h *Hub) componentOwnerLocked(prefix string) string {
	for id, c := range h.bus.current {
		if info := c.presence.component; info != nil && slices.Contains(info.Prefixes, prefix) {
			return id
		}
	}
	return ""
}

func (h *Hub) componentPrefixClaimedLocked(prefix string) string {
	if owner := h.bus.componentPrefixes[prefix]; owner != "" {
		return owner
	}
	return h.componentOwnerLocked(prefix)
}

func (h *Hub) releaseComponentPrefixes(id string) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	for prefix, owner := range h.bus.componentPrefixes {
		if owner == id {
			delete(h.bus.componentPrefixes, prefix)
		}
	}
}

// componentsResponse is the reply to GET /api/v1/components: the online peer components.
type componentsResponse struct {
	Components []componentInfo `json:"components"`
}

func (h *Hub) componentRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/components", func(w http.ResponseWriter, r *http.Request) {
		components := []componentInfo{}
		for _, p := range h.busRoster() {
			if p.component != nil {
				components = append(components, *p.component)
			}
		}
		writeJSON(w, componentsResponse{Components: components})
	})
}

// sanitizeComponentResponse prevents peer components from setting Hub-origin cookies,
// issuing arbitrary browser redirects, or executing active HTML/SVG on the Hub origin.
func sanitizeComponentResponse(res *http.Response) {
	if res == nil {
		return
	}
	res.Header.Del("Set-Cookie")
	res.Header.Del("Clear-Site-Data")
	res.Header.Del("Refresh")
	res.Header.Set("X-Content-Type-Options", "nosniff")
	res.Header.Set("X-Frame-Options", "DENY")
	res.Header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		res.Header.Del("Location")
	}
	if ct := res.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err == nil {
			switch strings.ToLower(mt) {
			case "text/html", "application/xhtml+xml", "image/svg+xml":
				res.Header.Set("Content-Disposition", "attachment")
			}
		}
	}
}
