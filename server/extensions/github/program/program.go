// Package program serves the same GitHub connector in personad and in a standalone package.
//
//persona:layer application
package program

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	gh "github.com/nwverse/persona/server/extensions/github"
)

const id = "github"

//go:embed tools.json
var toolsJSON []byte

var definitions struct {
	Read    []wire.ConnectorTool
	Actions []wire.ConnectorTool
}

func init() {
	if err := json.Unmarshal(toolsJSON, &definitions); err != nil {
		panic(err)
	}
}

func Run(ctx context.Context, _ string) error {
	return ext.Serve(ctx, os.Stdin, os.Stdout, New())
}

func New() ext.Program { return (&connector{}).program() }

func (c *connector) program() ext.Program {
	var manifest wire.Manifest
	if err := json.Unmarshal(gh.Manifest, &manifest); err != nil {
		panic(err)
	}
	handle := c.methods(manifest).For(id)
	return ext.Program{
		ID: id, Version: manifest.Version, Manifest: gh.Manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if in.Info().ID != id {
				return nil, ext.NoContribution(in.Info().ID)
			}
			c.hub = hub
			if in.On("connectors", id) {
				if err := c.initialize(ctx, in); err != nil {
					return nil, err
				}
			}
			return map[string]any{"connectors": manifest.Contributes.Connectors}, nil
		},
		Namespaces: map[string]ext.Handler{ext.ConnectorNamespace: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if c.life == nil && method != "logout" {
				return nil, ext.NoContribution(id)
			}
			return handle(ctx, method, raw)
		}},
	}
}

func (c *connector) methods(manifest wire.Manifest) ext.Methods {
	var actions writes[wire.ConnectorCallResult]
	var recalls writes[wire.ConnectorRecallDoResult]
	return ext.Methods{
		"manifest": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorManifest, error) {
			b, _ := json.Marshal(manifest.Contributes.Connectors[0])
			m := wire.ConnectorManifest{Protocol: 2}
			err := json.Unmarshal(b, &m)
			return m, err
		}),
		"status": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorStatus, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.auth.Source != "" {
				c.once.Do(func() { go c.watch(c.life) })
			}
			st := c.status
			if st.State == wire.ConnectorStateOk && !c.limitedUntil(time.Now()).IsZero() {
				st.State = wire.ConnectorStateRateLimited
				st.Error = c.messages["rate_limited"]
			}
			switch st.State {
			case wire.ConnectorStateNotSignedIn:
				st.Error = c.messages["signed_out"]
			case wire.ConnectorStateError:
				st.Error = c.messages["check_failed"]
			}
			switch c.auth.Source {
			case gh.SourceMachine:
				st.Via = strings.ReplaceAll(c.messages["via_machine"], "{machine}", c.machineName)
			case gh.SourceDevice:
				if c.saved.Token != "" && gh.MatchesHost(c.saved.Host, c.host) {
					st.Via = c.messages["via_device"]
				}
			}
			return st, nil
		}),
		"machines.online": ext.Method(func(_ context.Context, p wire.ConnectorMachineParams) (wire.Empty, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.auth.Source == gh.SourceMachine && c.auth.Machine == p.Machine {
				// The selected computer may have changed logins while disconnected.
				c.acct.Replace("")
				c.clearRateStateLocked()
				c.auth.Scopes, c.auth.ScopesKnown = nil, false
				c.status = wire.ConnectorStatus{State: wire.ConnectorStateStarting}
				c.signal()
			}
			return wire.Empty{}, nil
		}),
		"auth.get": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorAuth, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.auth, nil
		}),
		"auth.set":   ext.Method(c.setAuth),
		"login.step": ext.Method(c.login),
		"logout":     ext.Method(c.logout),
		"options.get": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorOptions, error) {
			raw, err := json.Marshal(c.options())
			return wire.ConnectorOptions{Options: raw}, err
		}),
		"options.set":     ext.Method(c.setOptions),
		"archive.changes": ext.Method(c.changes),
		"inbox.collect":   ext.Method(c.collect),
		"inbox.reply":     ext.Method(c.reply),
		"inbox.settle":    ext.Method(c.settle),
		"thread.page": ext.Method(func(ctx context.Context, p wire.ConnectorThreadParams) (wire.ConnectorThreadPage, error) {
			return c.Thread(ctx, p.Thread, p.Before, p.Limit)
		}),
		"thread.media": ext.Method(func(ctx context.Context, p wire.ConnectorMediaParams) (wire.ConnectorMedia, error) {
			return c.Media(ctx, p.Ref)
		}),
		"tools.list": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorTools, error) {
			snapshot := wire.ConnectorTool{Name: gh.SnapshotTool, Description: "Read a pull request check snapshot.", InputSchema: json.RawMessage(`{"type":"object"}`)}
			return wire.ConnectorTools{Tools: append(slices.Clone(definitions.Read), snapshot)}, nil
		}),
		"tools.call": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
			request := gh.Request(c.read)
			if p.Name == gh.SnapshotTool {
				raw, err := request.Snapshot(ctx, c.host, p.Args, validRepo, c.ratesLow)
				if err != nil {
					c.mu.Lock()
					delay := time.Until(c.limitedUntil(time.Now()))
					c.mu.Unlock()
					if delay > 0 {
						data, _ := json.Marshal(map[string]float64{"retry_after": delay.Seconds()})
						return wire.ConnectorCallResult{}, &ext.Error{Code: wire.ConnectorErrorCodeRateLimited, Message: c.messages["rate_limited"], Data: data}
					}
				}
				return wire.ConnectorCallResult{Text: string(raw)}, err
			}
			text, err := request.Call(ctx, p.Name, p.Args, validRepo)
			return wire.ConnectorCallResult{Text: text}, err
		}),
		"catalog.list": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorCatalog, error) {
			src := wire.ConnectorCatalogSource{ID: id, Name: manifest.Name}
			for _, t := range definitions.Read {
				src.Tools = append(src.Tools, wire.ConnectorCatalogTool{Name: strings.TrimPrefix(t.Name, id+"_"), ReadOnly: true, Description: t.Description, InputSchema: t.InputSchema})
			}
			return wire.ConnectorCatalog{Sources: []wire.ConnectorCatalogSource{src}}, nil
		}),
		"catalog.call": ext.Method(func(ctx context.Context, p wire.ConnectorCatalogCallParams) (wire.ConnectorCallResult, error) {
			name := id + "_" + p.Tool
			if p.Source != id || !slices.Contains(gh.ReadNames(), name) {
				return wire.ConnectorCallResult{}, ext.NoContribution(p.Tool)
			}
			raw, _, err := gh.Request(c.read).CallJSON(ctx, name, p.Args, validRepo)
			return wire.ConnectorCallResult{Text: string(raw)}, err
		}),
		"actions.list": ext.Method(func(context.Context, wire.ConnectorParams) (wire.ConnectorTools, error) {
			if !c.canWrite(c.current()) {
				return wire.ConnectorTools{}, nil
			}
			return wire.ConnectorTools{Tools: definitions.Actions}, nil
		}),
		"actions.describe": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorDescribeResult, error) {
			if _, err := gh.ParseWrite(p.Name, p.Args, validRepo); err != nil {
				return wire.ConnectorDescribeResult{}, err
			}
			visible, summary := gh.Request(c.read).Describe(ctx, p.Name, p.Args, validRepo)
			return wire.ConnectorDescribeResult{Action: wire.ConnectorAction{Name: p.Name, Visible: visible, Format: "markdown"}, Summary: summary}, nil
		}),
		"actions.do": ext.Method(func(ctx context.Context, p wire.ConnectorDoParams) (wire.ConnectorCallResult, error) {
			return actions.do(p.RequestID, func() (wire.ConnectorCallResult, error) { return c.post(ctx, p.Name, p.Args) })
		}),
		"recall.can": ext.Method(func(_ context.Context, p wire.ConnectorRecallCanParams) (wire.ConnectorRecallCanResult, error) {
			return wire.ConnectorRecallCanResult{Can: gh.CanRecall(p.Action) && c.canWrite(c.current())}, nil
		}),
		"recall.do": ext.Method(func(ctx context.Context, p wire.ConnectorRecallDoParams) (wire.ConnectorRecallDoResult, error) {
			return recalls.do(p.RequestID, func() (wire.ConnectorRecallDoResult, error) { return c.recall(ctx, p) })
		}),
	}
}

func (c *connector) recall(ctx context.Context, p wire.ConnectorRecallDoParams) (wire.ConnectorRecallDoResult, error) {
	target, _ := json.Marshal(p.Target)
	cannot, unknown, unavailable := errors.New("not recallable"), errors.New("outcome unknown"), errors.New("unavailable")
	err := gh.Request(c.read).Recall(ctx, p.Action, p.MessageRef, target, gh.RecallOptions{
		Timeout: 30 * time.Second, ProbeTimeout: 5 * time.Second, ValidRepo: validRepo,
		BeforeSending: func(err error) bool {
			return errors.Is(err, gh.ErrAccountChanged) || errors.Is(err, gh.ErrUnauthorized)
		},
		ErrCannotRecall: cannot, ErrRecallUnknown: unknown, ErrRecallUnavailable: unavailable,
	})
	result := wire.ConnectorRecallDoResult{Status: wire.ConnectorRecallOutcomeDone}
	if err != nil {
		result.Error = err.Error()
		switch {
		case errors.Is(err, cannot):
			result.Status = wire.ConnectorRecallOutcomeNotRecallable
		case errors.Is(err, unknown):
			result.Status = wire.ConnectorRecallOutcomeUnknown
		case errors.Is(err, unavailable):
			result.Status = wire.ConnectorRecallOutcomeUnavailable
		default:
			result.Status = wire.ConnectorRecallOutcomeRefused
		}
	}
	return result, nil
}
