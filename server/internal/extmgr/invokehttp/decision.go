// Package invokehttp decides whether a call to another extension's own HTTP path is a direct call to a registered
// invoke_http endpoint (docs/extensions/extensions.md "Exported extension points").
//
// Path closure comes only from the contributor's own manifest; whether the owner, form and live registration allow the
// call is decided separately. The package knows no business behind the endpoint.
//
//persona:layer library
package invokehttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/extpath"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Kind is the outcome of Classify.
type Kind = string

const (
	None    Kind = "" // not invoke-related; ordinary extensions.call scope rules apply
	Allow   Kind = "allow"
	Attempt Kind = "attempt" // owner attempted a non-forwardable invoke call; extension_not_called
	Closed  Kind = "closed"  // registered path whose caller is not its owner
)

// Target is the route id and the path on the extension's HTTP side, raw (escaped) and decoded.
type Target struct {
	id          string
	rawRest     string
	decodedRest string
}

// RouteTarget is the target when ParseTarget cannot name an invoke route (the "-" management prefix): no raw
// spelling, so verbatim closure matching never applies.
func RouteTarget(id, decodedRest string) Target {
	return Target{id: id, decodedRest: decodedRest}
}

// ParseTarget parses the mux target from an escaped extension URL, decoding each segment as the router does, so an
// encoded "extensions" prefix cannot bypass the decision.
func ParseTarget(escapedPath string) (Target, bool) {
	segs := strings.Split(escapedPath, "/")
	if len(segs) < 5 {
		return Target{}, false
	}
	dec := make([]string, len(segs))
	for i, seg := range segs {
		d, err := url.PathUnescape(seg)
		if err != nil {
			return Target{}, false
		}
		dec[i] = d
	}
	if dec[1] != "api" || dec[2] != "v1" || dec[3] != "extensions" || dec[4] == "" || dec[4] == "-" {
		return Target{}, false
	}
	return Target{id: dec[4], rawRest: "/" + strings.Join(segs[5:], "/"),
		decodedRest: "/" + strings.Join(dec[5:], "/")}, true
}

type endpoint struct{ owner, point, path string }

// closure lists the invoke paths the target extension's own manifest registers, independent of the owner's state.
func closure(reg *extension.Registry, target string) []endpoint {
	if reg == nil {
		return nil
	}
	p := reg.Snapshot(target)
	if p == nil || p.Full == nil {
		return nil
	}
	var out []endpoint
	for _, key := range extension.InvokeEndpointKeys(p.Full) {
		pointKey, path, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		owner, point, ok := extension.SplitExported(pointKey)
		if !ok {
			continue
		}
		out = append(out, endpoint{owner: owner, point: point, path: path})
	}
	return out
}

func ownerOfInvokePoint(reg *extension.Registry, ext string) bool {
	if reg == nil || ext == "" {
		return false
	}
	p := reg.Snapshot(ext)
	return p != nil && p.Full != nil && p.Full.InvokeHTTP()
}

// hasCallGrant is the single authority source for extensions.call: the caller's recorded grant, which hub_api covers
// even though EveryScope omits the dynamic extensions.call:<target> name.
func hasCallGrant(reg *extension.Registry, caller, target string) bool {
	if reg == nil || caller == "" {
		return false
	}
	p := reg.Snapshot(caller)
	if p == nil {
		return false
	}
	g := p.Record.Granted
	return g.FullHub() || slices.Contains(g.Hub, extwire.ScopeCallPrefix+target)
}

// Classify decides path closure, caller and form first, and consults the live registration only for a matching owner.
func Classify(ctx context.Context, reg *extension.Registry, role, caller, method, fullPath string, tg Target, hasQuery bool) Kind {
	canonical := extpath.Canonical(tg.decodedRest)
	var matched []endpoint
	for _, e := range closure(reg, tg.id) {
		if underPath(canonical, strings.ToLower(e.path)) {
			matched = append(matched, e)
		}
	}
	isExtension := role == "extension" && caller != ""
	if len(matched) > 0 {
		var ownerEndpoints []endpoint
		for _, e := range matched {
			if e.owner == caller {
				ownerEndpoints = append(ownerEndpoints, e)
			}
		}
		if !isExtension || len(ownerEndpoints) == 0 {
			return Closed
		}
		if method != http.MethodPost || hasQuery {
			return Attempt
		}
		verbatim := slices.ContainsFunc(ownerEndpoints, func(e endpoint) bool { return e.path == tg.rawRest })
		if !verbatim || !liveExact(ctx, reg, tg.id, ownerEndpoints, tg.rawRest) {
			return Attempt
		}
		return Allow
	}
	if isExtension && ownerOfInvokePoint(reg, caller) && extwire.ExtensionCallScope(fullPath) != "" &&
		!hasCallGrant(reg, caller, tg.id) {
		return Attempt
	}
	return None
}

func liveExact(ctx context.Context, reg *extension.Registry, target string, ownerEndpoints []endpoint, rawRest string) bool {
	for _, e := range ownerEndpoints {
		if e.path != rawRest {
			continue
		}
		if liveFor(ctx, reg, target, e) {
			return true
		}
	}
	return false
}

func underPath(canonical, registered string) bool {
	return canonical == registered || strings.HasPrefix(canonical, registered+"/")
}

func liveFor(ctx context.Context, reg *extension.Registry, target string, e endpoint) bool {
	owner := reg.Snapshot(e.owner)
	if owner == nil || owner.Full == nil {
		return false
	}
	point := owner.Full.Exported(e.point)
	if point == nil || !point.InvokeHTTP {
		return false
	}
	for _, c := range reg.ContributionsToContext(ctx, e.owner)[e.point] {
		if c.Extension != target {
			continue
		}
		var item struct {
			InvokePath string `json:"invoke_path"`
		}
		if json.Unmarshal(c.Item, &item) == nil && item.InvokePath == e.path {
			return true
		}
	}
	return false
}

// Authorize is the Hub extensions.authorize verdict; handled=false leaves ordinary scope checks to the caller.
func Authorize(reg *extension.Registry, caller, method, escapedPath string) (ok, handled bool, scope string) {
	tg, ok := ParseTarget(escapedPath)
	if !ok {
		return false, false, ""
	}
	switch Classify(context.Background(), reg, "extension", caller, method, escapedPath, tg, false) {
	case None:
		return false, false, ""
	case Closed:
		return false, true, extwire.ScopeCallPrefix + tg.id
	default: // Allow or Attempt: relay; the forward guard decides delivery
		return true, true, ""
	}
}

const (
	PassNone = iota
	PassAllow
	Refused
)

// NotCalled writes the fixed pre-forward failure code.
func NotCalled(w http.ResponseWriter, err error) {
	apierr.WriteCode(w, http.StatusConflict, "extension_not_called", err)
}

// Guard enforces the decision on the forward path. afterStart requires Allow after the start wait; any other verdict,
// including None when the registration vanished, is a definite not-called.
func Guard(w http.ResponseWriter, r *http.Request, reg *extension.Registry, role, caller string, tg Target, afterStart, current bool) int {
	kind := Classify(r.Context(), reg, role, caller, r.Method, r.URL.EscapedPath(), tg, r.URL.RawQuery != "")
	switch kind {
	case None:
		if afterStart {
			NotCalled(w, errors.New("the registration disappeared while the extension was starting; nothing was called"))
			return Refused
		}
		return PassNone
	case Closed:
		apierr.WriteCode(w, http.StatusForbidden, "permission_denied",
			errors.New("this endpoint is only available to the extension point owner"))
		return Refused
	case Attempt:
		NotCalled(w, errors.New("the registration or request is not usable now; nothing was called"))
		return Refused
	case Allow:
		if !current {
			NotCalled(w, errors.New("the registration's program was not ready or changed while starting; nothing was called"))
			return Refused
		}
		return PassAllow
	}
	return PassNone
}
