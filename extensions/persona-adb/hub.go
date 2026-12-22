package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
)

// hubConfig is the manifest configuration subset.
type hubConfig struct {
	Machines              []string `json:"machines"`
	ADBPath               string   `json:"adb_path"`
	RequireConfirmation   *bool    `json:"require_confirmation"`
	AllowedSerials        []string `json:"allowed_serials"`
	CommandTimeoutSeconds int      `json:"command_timeout_seconds"`
}

func (c hubConfig) confirmationRequired() bool {
	return c.RequireConfirmation == nil || *c.RequireConfirmation
}

func (c hubConfig) machine() string {
	if len(c.Machines) > 0 {
		return strings.TrimSpace(c.Machines[0])
	}
	return ""
}

func (c hubConfig) timeoutS() int {
	if c.CommandTimeoutSeconds <= 0 {
		return 30
	}
	return c.CommandTimeoutSeconds
}

// hubApp holds the hub-side runtime state.
type hubApp struct {
	mu      sync.RWMutex
	cfg     hubConfig
	hub     *ext.Hub
	audit   *auditLog
	leases  *leaseTable
	dataDir string
	started time.Time
}

func hubProgram() ext.Program {
	app := &hubApp{leases: newLeaseTable(), started: time.Now()}
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg hubConfig
			if err := in.Config(&cfg); err != nil {
				return nil, err
			}
			app.mu.Lock()
			app.cfg = cfg
			app.hub = hub
			app.dataDir = in.Info().DataDir
			app.audit = newAuditLog(app.dataDir)
			app.mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return app.handleConnector(ctx, method, params)
			},
		},
	}
}

type connectorEnvelope struct {
	Contribution   string          `json:"contribution"`
	Name           string          `json:"name"`
	Args           json.RawMessage `json:"args"`
	RequestID      string          `json:"request_id"`
	ConversationID string          `json:"conversation_id,omitempty"`
}

func (a *hubApp) handleConnector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "status":
		return a.status(ctx), nil
	case "tools.list":
		// With cards disabled the hub calls write tools directly through
		// tools.call, so they must be listed; otherwise only reads are listed
		// and writes are offered through actions.list + actions.do.
		a.mu.RLock()
		noCard := !a.cfg.confirmationRequired()
		a.mu.RUnlock()
		if noCard {
			return map[string]any{"tools": allTools()}, nil
		}
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		var in connectorEnvelope
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if isWriteTool(in.Name) && a.cfg.confirmationRequired() {
			return nil, fmt.Errorf("tool %s requires confirmation via actions.do while require_confirmation is enabled", in.Name)
		}
		text, err := a.callTool(ctx, in.Name, in.Args, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		var in connectorEnvelope
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		return a.describeAction(ctx, in.Name, in.Args)
	case "actions.do":
		var in connectorEnvelope
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if strings.TrimSpace(in.RequestID) == "" {
			return nil, errors.New("actions.do needs a nonempty request_id")
		}
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}

func (a *hubApp) status(ctx context.Context) map[string]any {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	st := map[string]any{
		"ok":             true,
		"extension":      about.ID,
		"version":        about.Version,
		"machine":        cfg.machine(),
		"confirmation":   cfg.confirmationRequired(),
		"allowedDevices": cfg.AllowedSerials,
	}
	if cfg.machine() == "" {
		st["state"] = "not_configured"
		st["message"] = "未选择 ADB 跳板节点：在扩展设置里选择一台与手机同局域网、已 adb 配对的 Persona 节点。"
		return st
	}
	ping := a.nodeCall(ctx, cfg.machine(), adbwire.Call{Op: "ping"})
	if ping.Error != "" || !ping.OK {
		st["state"] = "node_unreachable"
		st["message"] = "跳板节点不可达或 persona-adb node 程序未运行：" + ping.Message
		return st
	}
	devs := a.listDevices(ctx)
	// Hub connector status gate only accepts connectorwire.StateOK ("ok");
	// any other state (including the extension's internal "ready") makes the
	// registry refuse every tool call as "<name> is not available: ready".
	st["state"] = "ok"
	st["devices"] = devs.Devices
	return st
}

// nodeCall forwards one adbwire.Call to the configured machine's node
// program through the hub nodes.call channel.
func (a *hubApp) nodeCall(ctx context.Context, machine string, call adbwire.Call) adbwire.Result {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub == nil {
		return adbwire.Result{OK: false, Error: "no_hub", Message: "hub handle unavailable"}
	}
	var out adbwire.Result
	err := hub.Call(ctx, "nodes.call", map[string]any{
		"machine": machine,
		"method":  "connector.call",
		"params":  call,
	}, &out)
	if err != nil {
		var coded *ext.Error
		if errors.As(err, &coded) {
			return adbwire.Result{OK: false, Error: "node_" + coded.Code, Message: coded.Message}
		}
		return adbwire.Result{OK: false, Error: "node_call_failed", Message: err.Error()}
	}
	return out
}

// nodeCallText forwards an Op=text call and decodes the structured trace.
func (a *hubApp) nodeCallText(ctx context.Context, machine string, call adbwire.Call) adbwire.TextResult {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	var out adbwire.TextResult
	if hub == nil {
		return adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "no_hub"}}
	}
	err := hub.Call(ctx, "nodes.call", map[string]any{
		"machine": machine,
		"method":  "connector.call",
		"params":  call,
	}, &out)
	if err != nil {
		var coded *ext.Error
		if errors.As(err, &coded) {
			return adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "node_" + coded.Code, Message: coded.Message}}
		}
		return adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "node_call_failed", Message: err.Error()}}
	}
	return out
}

// nodeCallAny forwards and decodes into a richer result (devices report).
func (a *hubApp) nodeCallDevices(ctx context.Context, machine string, call adbwire.Call) adbwire.DevicesResult {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	var out adbwire.DevicesResult
	if hub == nil {
		return adbwire.DevicesResult{Result: adbwire.Result{OK: false, Error: "no_hub"}}
	}
	err := hub.Call(ctx, "nodes.call", map[string]any{
		"machine": machine,
		"method":  "connector.call",
		"params":  call,
	}, &out)
	if err != nil {
		var coded *ext.Error
		if errors.As(err, &coded) {
			return adbwire.DevicesResult{Result: adbwire.Result{OK: false, Error: "node_" + coded.Code, Message: coded.Message}}
		}
		return adbwire.DevicesResult{Result: adbwire.Result{OK: false, Error: "node_call_failed", Message: err.Error()}}
	}
	return out
}

// nodeCallMDNS forwards an mdns discovery call and decodes the richer result.
func (a *hubApp) nodeCallMDNS(ctx context.Context, machine string, call adbwire.Call) adbwire.MDNSResult {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	var out adbwire.MDNSResult
	if hub == nil {
		return adbwire.MDNSResult{Result: adbwire.Result{OK: false, Error: "no_hub"}}
	}
	err := hub.Call(ctx, "nodes.call", map[string]any{
		"machine": machine,
		"method":  "connector.call",
		"params":  call,
	}, &out)
	if err != nil {
		var coded *ext.Error
		if errors.As(err, &coded) {
			return adbwire.MDNSResult{Result: adbwire.Result{OK: false, Error: "node_" + coded.Code, Message: coded.Message}}
		}
		return adbwire.MDNSResult{Result: adbwire.Result{OK: false, Error: "node_call_failed", Message: err.Error()}}
	}
	return out
}

func (a *hubApp) listDevices(ctx context.Context) adbwire.DevicesResult {
	a.mu.RLock()
	machine := a.cfg.machine()
	a.mu.RUnlock()
	if machine == "" {
		return adbwire.DevicesResult{Result: adbwire.Result{OK: false, Error: "no_machine", Message: "no ADB jump node configured"}}
	}
	return a.nodeCallDevices(ctx, machine, adbwire.Call{Op: "devices"})
}

// authorizeSerial applies the owner's serial allow-list and resolves an empty
// selector against the online device set.
func (a *hubApp) authorizeSerial(ctx context.Context, serial string) (string, error) {
	a.mu.RLock()
	allowed := append([]string(nil), a.cfg.AllowedSerials...)
	a.mu.RUnlock()
	serial = strings.TrimSpace(serial)
	if serial == "" {
		devs := a.listDevices(ctx)
		if !devs.OK {
			return "", fmt.Errorf("cannot resolve device: %s", devs.Message)
		}
		var ready []adbwire.Device
		for _, d := range devs.Devices {
			if d.State == "device" {
				ready = append(ready, d)
			}
		}
		if len(ready) == 0 {
			return "", errors.New("no authorized online adb device (state=device); check pairing and wireless debugging")
		}
		if len(ready) > 1 {
			return "", errors.New("multiple adb devices online; pass serial explicitly or configure allowed_serials")
		}
		serial = ready[0].Serial
	}
	if len(allowed) > 0 {
		for _, s := range allowed {
			if s == serial {
				return serial, nil
			}
		}
		return "", fmt.Errorf("serial %q is not in allowed_serials", serial)
	}
	return serial, nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var _ = time.Now
