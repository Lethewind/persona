// Package computerport is how the computer-use module reaches the node (docs/architecture/core-and-modules.md
// "The node's modules"): the built-in programs ego (ego lite's browser) and, later, cua (Computer Use) are this
// computer's peripherals, driven through the node's built-in program routing (internal/node/builtin.go) and asked by
// the hub over plugin.node.call. The node's composition root (internal/modules/all/node) provides the module's
// bridge; a build without the module (persona_without_computer_use, persona_core_only) provides none, and the node
// lists no ego program in node.info, so the hub offers no browser control on this computer; so does a node whose hub
// announced the module switched off (moduleswitch.FromFeatures). It is its own package so that the composition root
// need not import internal/node.
//
//persona:layer library
package computerport

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/moduleswitch"

	"github.com/nwverse/persona/server/internal/proto"
)

// BrowserBridge is the ego browser program's methods, as the node routes them (internal/node/builtin.go). Every
// signature uses the strong proto/wire types; no bridge value is degraded to map[string]any.
type BrowserBridge interface {
	// Status is ego lite's state on this computer and whether it is reachable.
	Status(ctx context.Context) proto.Browser
	// Install starts the ego lite install background job; its state comes back with Status.
	Install(ctx context.Context) (proto.Browser, error)
	// Open starts ego lite (or its first-setup) as a background job; its state comes back with Status.
	Open(ctx context.Context) (proto.Browser, error)
	// Cancel stops a running install; the open job waits on the Mac's own windows.
	Cancel(ctx context.Context) proto.Browser
	// Call runs one assistant browser script in ego.
	Call(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error)
	// DownloadInfo resolves a browser download's metadata for chunked transfer.
	DownloadInfo(params json.RawMessage) (proto.BrowserDownloadInfo, error)
	// DownloadChunk reads one byte range of a resolved download.
	DownloadChunk(params json.RawMessage) (proto.BrowserDownloadChunk, error)
	// CookiesList lists the sites with sign-ins in ego's profile, never cookie values.
	CookiesList(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error)
	// CookiesImport imports the cookies the user picked into ego's profile.
	CookiesImport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error)
	// CookiesClear clears the cookies of the given sites, or all of them.
	CookiesClear(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error)
	// CookiesExport returns non-expired cookies for the requested registrable sites for cross-machine sync.
	CookiesExport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookieExport, error)
}

// The port name ends with the package name so the composition-root switch checker (moduleswitch/switchtest) can match
// computerport.ProvideBrowser's call to this seam.
var browserPort = moduleswitch.NewPort[BrowserBridge]("node/computerport")

// ProvideBrowser sets the computer-use module's ego bridge under its module id; the node's composition root calls it
// from init.
func ProvideBrowser(module string, b BrowserBridge) { browserPort.Provide(module, b) }

// Browser is the module's ego bridge, nil when this build has no computer-use module or the switch set it off.
func Browser(s moduleswitch.Set) BrowserBridge {
	b, _ := browserPort.Get(s)
	return b
}

// FillTaker consumes a secret-fill ticket staged by the node core's secret stage (secret.stage with fill) and returns
// its values, removing the ticket; nil when it is unknown, used, expired or an Agent start's. The node core registers
// the process secret stage's takeFill at startup; the computer-use browser module calls it so it never imports the
// node root. Unlike Browser this is always-on core state, so it is a plain injectable function rather than a
// switchable module port.
type FillTaker func(ticket string) [][]byte

var fillTaker FillTaker

// ProvideFillTaker registers the node core's fill-ticket reader. Called once by the node root's wiring.
func ProvideFillTaker(t FillTaker) { fillTaker = t }

// TakeFill consumes ticket's staged fill values. It returns nil when the core did not register a reader (a build or a
// test without the stage) or the ticket is gone.
func TakeFill(ticket string) [][]byte {
	if fillTaker == nil {
		return nil
	}
	return fillTaker(ticket)
}
