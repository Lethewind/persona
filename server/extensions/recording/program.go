// Package recordingext is the recording standard extension's composition
// root. Both the standalone binary and personad's built-in subcommand enter
// through the same ext.Main program. Initialization builds the authenticated
// KB, session, audio and transcription clients before any business route is
// admitted; the SDK owns liveness and process-wide HTTP shutdown.
//
//persona:layer application
package recordingext

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	extensionID         = "recording"
	extensionVersion    = "0.1.0"
	captureTokenEnv     = "PERSONA_RECORDING_CAPTURE_TOKEN"
	recordingAPIPrefix  = "/api/v1/recordings"
	authorizationScheme = "Bearer "
)

// Manifest is the embedded extension manifest, shared by both entrypoints.
//
//go:embed manifest.json
var Manifest []byte

// Program builds the recording extension program.
func Program() ext.Program {
	gateway := newRecordingGateway()
	return ext.Program{
		ID:       extensionID,
		Version:  extensionVersion,
		Manifest: Manifest,
		HTTP:     gateway,
		Init:     gateway.init,
		Drain:    gateway.drainRPC,
		Namespaces: map[string]ext.Handler{
			"kb": func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
				if method != "changed" {
					return nil, ext.UnknownMethod(method)
				}
				if app := gateway.app.Load(); app != nil {
					app.background.wakeUp()
				}
				return struct{}{}, nil
			},
		},
	}
}

type recordingGateway struct {
	app   atomic.Pointer[runtimeApp]
	token string
}

func newRecordingGateway() *recordingGateway {
	return &recordingGateway{token: os.Getenv(captureTokenEnv)}
}

// newHTTPHandler retains the composition root's plain handler constructor for
// focused socket tests. Production uses the same gateway through Program.
func newHTTPHandler() http.Handler { return newRecordingGateway() }

func (g *recordingGateway) init(ctx context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
	app, err := newRuntimeApp(hub, g.token)
	if err != nil {
		return nil, err
	}
	g.app.Store(app)
	app.background.start(ctx)
	return nil, nil
}

func (g *recordingGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if isCapturePath(r.URL.Path) {
		app := g.app.Load()
		if app == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "recording_not_ready", "recording extension is initializing")
			return
		}
		if !validBearer(r.Header.Get("Authorization"), g.token) {
			writeGatewayError(w, http.StatusUnauthorized, "unauthorized", "a valid recording capture token is required")
			return
		}
		app.capture.Handler().ServeHTTP(w, r)
		return
	}
	if isRecordingAPIPath(r.URL.Path) {
		app := g.app.Load()
		if app == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "recording_not_ready", "recording extension is initializing")
			return
		}
		if !validBearer(r.Header.Get("Authorization"), g.token) {
			writeGatewayError(w, http.StatusUnauthorized, "unauthorized", "a valid recording API credential is required")
			return
		}
		role := r.Header.Get("X-Persona-Role")
		if role != "" && role != "full" {
			writeGatewayError(w, http.StatusForbidden, "forbidden", "full recording credentials are required")
			return
		}
		app.api.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"recording_http_not_declared"}`))
}

func isCapturePath(path string) bool {
	return path == "/capture" || strings.HasPrefix(path, "/capture/")
}

func isRecordingAPIPath(path string) bool {
	return path == recordingAPIPrefix || strings.HasPrefix(path, recordingAPIPrefix+"/")
}

func validBearer(header, token string) bool {
	if token == "" || !strings.HasPrefix(header, authorizationScheme) {
		return false
	}
	got := strings.TrimPrefix(header, authorizationScheme)
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

type gatewayError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeGatewayError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = writeJSONValue(w, gatewayError{Error: code, Message: message})
}

func (g *recordingGateway) drainRPC(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
	app := g.app.Load()
	if app == nil {
		return wire.DrainResult{}, errors.New("recording extension is not ready")
	}
	switch req.Action {
	case wire.DrainActionStatus:
		return app.drainStatus(), nil
	case wire.DrainActionResume:
		app.capture.Resume()
		app.background.resume()
		result := app.drainStatus()
		result.Resumed = true
		return result, nil
	case wire.DrainActionDrain:
		if req.TimeoutMS > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutMS)*time.Millisecond)
			defer cancel()
		}
		app.capture.BeginQuiesce()
		backgroundErr := app.background.drain(ctx)
		captureErr := app.capture.Drain(ctx)
		result := app.drainStatus()
		result.Drained = backgroundErr == nil && captureErr == nil && result.SafeToCutover
		return result, errors.Join(backgroundErr, captureErr)
	default:
		return wire.DrainResult{}, ext.UnknownMethod("drain:" + string(req.Action))
	}
}

// manifestProbeRequested reports the read-only argv used by both entries.
func manifestProbeRequested() bool {
	return len(os.Args) > 1 && os.Args[1] == "manifest"
}

// Run is the built-in personad recording subcommand.
func Run(_ context.Context, _ string) error {
	if !manifestProbeRequested() && ext.Env().Socket == "" {
		return errors.New("recording extension: PERSONA_EXTENSION_SOCKET is required when runtime.http is enabled")
	}
	ext.Main(Program())
	return nil
}
