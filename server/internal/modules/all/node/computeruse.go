//go:build !persona_without_computer_use && !persona_core_only

package node

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/modules/computer-use/nodebrowser"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/proto"
)

// The computer-use module on the node: the built-in program ego (ego lite's agent browser) and, later, the Cua
// computer peripheral. The module's implementation lives under internal/modules/computer-use/nodebrowser; this is
// the thin composition adapter that hands it to the node core through computerport. A build with
// persona_without_computer_use or persona_core_only compiles this file out, so computerport.Browser is nil and the
// node lists no ego program in node.info.
func init() {
	computerport.ProvideBrowser("computer-use", computerUseBrowserBridge{})
}

// fillTakerOnce installs the core secret-stage ticket taker into the module before its first fill call. It is static
// composition (the taker exists in every build that links the core stage), not a runtime switch seam, so it is not an
// init registration; the module never imports the core port itself.
var fillTakerOnce sync.Once

// computerUseBrowserBridge adapts the nodebrowser package functions to the core's BrowserBridge port. It adds no
// behavior: the node root enriches Status with the shared machine-wide peripheral fields.
type computerUseBrowserBridge struct{}

func (computerUseBrowserBridge) Status(ctx context.Context) proto.Browser {
	return nodebrowser.Status(ctx)
}

func (computerUseBrowserBridge) Install(ctx context.Context) (proto.Browser, error) {
	return nodebrowser.Install(ctx)
}

func (computerUseBrowserBridge) Open(ctx context.Context) (proto.Browser, error) {
	return nodebrowser.Open(ctx)
}

func (computerUseBrowserBridge) Cancel(ctx context.Context) proto.Browser {
	return nodebrowser.Cancel(ctx)
}

func (b computerUseBrowserBridge) Call(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	fillTakerOnce.Do(func() { nodebrowser.SetFillValueTaker(computerport.TakeFill) })
	return nodebrowser.Call(ctx, params)
}

func (computerUseBrowserBridge) DownloadInfo(params json.RawMessage) (proto.BrowserDownloadInfo, error) {
	return nodebrowser.DownloadInfo(params)
}

func (computerUseBrowserBridge) DownloadChunk(params json.RawMessage) (proto.BrowserDownloadChunk, error) {
	return nodebrowser.DownloadChunk(params)
}

func (computerUseBrowserBridge) CookiesList(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error) {
	return nodebrowser.Cookies(ctx, "browser.cookies.list", params)
}

func (computerUseBrowserBridge) CookiesImport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error) {
	return nodebrowser.Cookies(ctx, "browser.cookies.import", params)
}

func (computerUseBrowserBridge) CookiesClear(ctx context.Context, params json.RawMessage) (*proto.BrowserCookies, error) {
	return nodebrowser.Cookies(ctx, "browser.cookies.clear", params)
}

func (computerUseBrowserBridge) CookiesExport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookieExport, error) {
	return nodebrowser.CookiesExport(ctx, params)
}
