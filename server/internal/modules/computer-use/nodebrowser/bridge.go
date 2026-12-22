package nodebrowser

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// The exported entry points the composition root (internal/modules/all/node) adapts to computerport.BrowserBridge.
// They are thin wrappers over the package's internals so the moved tests keep their white-box call sites. The node
// root enriches Status with the machine-wide peripheral fields before returning it over plugin.node.call.

// Install starts the ego lite install background job on macOS; Linux uses local loopback Chromium CDP.
func Install(ctx context.Context) (proto.Browser, error) {
	if browserOS == "linux" {
		return proto.Browser{}, errLinuxCDPLifecycle
	}
	if err := egoJob.Start("install", installEgo, nil); err != nil {
		return proto.Browser{}, err
	}
	return Status(ctx), nil
}

// Open starts ego lite (or its first-run setup) as a background job on macOS; Linux uses local loopback Chromium CDP.
func Open(ctx context.Context) (proto.Browser, error) {
	if browserOS == "linux" {
		return proto.Browser{}, errLinuxCDPLifecycle
	}
	if err := egoJob.Start("open", openEgo, nil); err != nil {
		return proto.Browser{}, err
	}
	return Status(ctx), nil
}

// Cancel stops a running install and returns the browser status; Linux uses local loopback Chromium CDP.
func Cancel(ctx context.Context) proto.Browser {
	if browserOS == "linux" {
		b := cdpStatus(ctx)
		if b.Note == "" {
			b.Note = errLinuxCDPLifecycle.Error()
		}
		return b
	}
	egoJob.CancelInstall()
	return Status(ctx)
}

// Call runs one assistant browser script in ego.
func Call(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	return browserCall(ctx, params)
}

// DownloadInfo resolves a browser download's metadata.
func DownloadInfo(params json.RawMessage) (proto.BrowserDownloadInfo, error) {
	return browserDownloadInfo(params)
}

// DownloadChunk reads one byte range of a resolved download.
func DownloadChunk(params json.RawMessage) (proto.BrowserDownloadChunk, error) {
	return browserDownloadChunk(params)
}

// Cookies lists, imports or clears sign-in cookies in ego's profile (or Linux CDP Chromium). method is the wire method
// name (browser.cookies.list / .import / .clear).
func Cookies(ctx context.Context, method string, params json.RawMessage) (*proto.BrowserCookies, error) {
	return browserCookies(ctx, method, params)
}

// CookiesExport exports non-expired cookies for the explicitly requested registrable sites for cross-machine sync.
func CookiesExport(ctx context.Context, params json.RawMessage) (*proto.BrowserCookieExport, error) {
	return browserCookiesExport(ctx, params)
}
