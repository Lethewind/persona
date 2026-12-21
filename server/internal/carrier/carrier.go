// Package carrier runs the manager that connects the Hub to its computers.
//
//persona:layer application
package carrier

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// Options configures a carrier. Configure supplies the required connection settings.
type Options struct {
	hub, token, id          string
	configFile, databaseURL string
	httpClient              *http.Client
	logf                    func(string, ...any)
}

// Configure uses the Hub URL and the token for manager id.
func Configure(hub, token, id string) Options {
	return Options{hub: hub, token: token, id: id}
}

// WithConfigFile sets the manager.json path for the devices settings and machine list.
func (o Options) WithConfigFile(path string) Options {
	o.configFile = path
	return o
}

// WithDatabaseURL enables persistence in the carrier's manager database.
func (o Options) WithDatabaseURL(url string) Options {
	o.databaseURL = url
	return o
}

// WithHTTPClient sets the transport for the bus and relays.
func (o Options) WithHTTPClient(client *http.Client) Options {
	o.httpClient = client
	return o
}

// WithLogf sets the logger for the bus and the devices manager.
func (o Options) WithLogf(logf func(string, ...any)) Options {
	o.logf = logf
	return o
}

// Carrier connects computers on behalf of its Hub.
type Carrier struct{ opts Options }

// New validates the connection settings. Run opens the database and bus.
func New(o Options) (*Carrier, error) {
	if o.id == "" || o.token == "" {
		return nil, errors.New("carrier requires a manager ID and token")
	}
	if _, err := bus.HTTPURL(o.hub, bus.Path); err != nil {
		return nil, err
	}
	return &Carrier{opts: o}, nil
}

// Run creates and runs a carrier until ctx ends, the Hub rejects its credentials, or bus.ErrSuperseded in enforce mode.
func Run(ctx context.Context, o Options) error {
	c, err := New(o)
	if err != nil {
		return err
	}
	return c.Run(ctx)
}

// Run connects the devices and keeps the bus open until ctx ends, the Hub rejects its credentials, or bus.ErrSuperseded in enforce mode.
func (c *Carrier) Run(ctx context.Context) error {
	o := c.opts
	var store devices.Store
	if o.databaseURL != "" {
		database, err := db.Open(ctx, o.databaseURL, db.ManagerSet)
		if err != nil {
			return fmt.Errorf("carrier database: %w", err)
		}
		defer database.Close()
		store = database
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	host, _ := os.Hostname()
	capabilities := []string{assistantwire.CapabilityConfigOwn, devicewire.DevelopmentPackagesCapability, devicewire.PublishedPackagesCapability}
	if o.configFile != "" {
		capabilities = append(capabilities, assistantwire.CapabilityMachinesOwn)
	}
	client := &bus.Client{
		Hub: o.hub, Token: o.token, HTTPClient: o.httpClient, Logf: o.logf,
		StopWhenRevoked: true, StopWhenRejected: true, StopWhenSuperseded: true,
		HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any {
			return map[string]any{
				"id": o.id, "host": host, "os": runtime.GOOS, "arch": runtime.GOARCH, "deploy": "carrier", "capabilities": capabilities,
			}
		},
		Cancels: map[string]bool{devicewire.MethodLinkSwitchBegin: true},
	}
	devs := devices.New(devices.Options{
		Hub: client, Store: store, ManagerID: o.id, ConfigFile: o.configFile, Logf: o.logf,
		Edition: update.ThisEdition, LocalNodeExecutable: localNodeExecutable(),
		Connected:  func() bool { return client.Peer() != nil },
		PackageHub: func() *bus.Client { return client },
		DialRelay: func(ctx context.Context, query string) (devices.Relay, error) {
			return bus.DialAt(ctx, o.hub, o.token, o.httpClient, devicewire.RelayPath, query)
		},
	})
	client.OnHello = func(result json.RawMessage) error {
		var reply struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(result, &reply); err != nil {
			return err
		}
		if reply.Role != bus.RoleManager {
			return fmt.Errorf("%w: carrier requires a manager token", bus.ErrRejected)
		}
		devs.Hello(result)
		go func() {
			if client.Wait(ctx) == nil {
				devs.BusUp()
			}
		}()
		return nil
	}
	httpHandler := devs.Handler(http.NotFoundHandler())
	client.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodHTTP {
			return serveCarrierHTTP(ctx, httpHandler, params)
		}
		if result, handled, err := devs.Request(ctx, method, params); handled {
			return result, err
		}
		return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
	}
	client.OnEvent = func(event string, params json.RawMessage) { devs.Event(event, params) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = devs.Run(ctx)
	}()
	err := client.Run(ctx)
	stop()
	<-done
	return err
}

// serveCarrierHTTP answers Hub-relayed device HTTP routes (http.request) via devices.Handler.
func serveCarrierHTTP(ctx context.Context, h http.Handler, params json.RawMessage) (assistantwire.HTTPResponse, error) {
	var p assistantwire.HTTPRequest
	if err := json.Unmarshal(params, &p); err != nil {
		return assistantwire.HTTPResponse{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	target := p.Path
	if p.Query != "" {
		target += "?" + p.Query
	}
	ctx = p.WithContext(ctx)
	r, err := http.NewRequestWithContext(ctx, p.Method, target, bytes.NewReader(p.Body))
	if err != nil {
		return assistantwire.HTTPResponse{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	r.Header = p.CanonicalHeader()
	r.ContentLength = int64(len(p.Body))
	rec := &carrierRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, r)
	res := rec.Result()
	return assistantwire.HTTPResponse{
		ShareAuthority:          rec.shareAuthority,
		AssistantShareAuthority: rec.assistantShareAuthority,
		Status:                  res.StatusCode,
		Header:                  map[string][]string(res.Header),
		Body:                    rec.Body.Bytes(),
	}.WithBodyGzip(p.AcceptBodyGzip), nil
}

type carrierRecorder struct {
	*httptest.ResponseRecorder
	shareAuthority          *devicewire.ShareAuthority
	assistantShareAuthority *devicewire.AssistantShareAuthority
}

func (w *carrierRecorder) SetShareAuthority(a devicewire.ShareAuthority) { w.shareAuthority = &a }
func (w *carrierRecorder) SetAssistantShareAuthority(a devicewire.AssistantShareAuthority) {
	w.assistantShareAuthority = &a
}

// The carrier does not include the node command. Use the installed persona-node
// beside it, or let exec find one on PATH.
func localNodeExecutable() string {
	if self, err := os.Executable(); err == nil {
		candidate := update.ProgramBeside(self, nodeproto.ProgramPersonaNode)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return nodeproto.ProgramPersonaNode
}
