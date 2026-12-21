// Package component connects a local HTTP service to a Persona Hub as a peer component.
//
//persona:layer application
package component

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
)

type (
	// Declaration names the component and the routes and events it provides.
	Declaration = extwire.ComponentDeclaration
	// UIEntry describes a destination declared by the component.
	UIEntry = extwire.ComponentUIEntry
	// NotifyRequest contains alert text and an optional same-origin route.
	NotifyRequest = extwire.ComponentNotify
	// NotifyResult describes how the Hub handled the alert.
	NotifyResult = extwire.ComponentNotifyResult
)

// Component serves Hub requests and sends events with the component's own token.
type Component struct {
	client    bus.Client
	events    []string
	handler   http.Handler
	notifyURL string
	running   atomic.Bool
}

// Option configures a component before it runs.
type Option func(*Component)

// WithHTTPClient sets the transport used for the bus, relays and notifications.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Component) { c.client.HTTPClient = client }
}

// WithLogf sets the bus logger.
func WithLogf(logf func(string, ...any)) Option {
	return func(c *Component) { c.client.Logf = logf }
}

// New prepares a component. The Hub sees its declaration when Run connects.
// Requests reach handler with their original API paths. A nil handler serves 404.
func New(hub, token string, declaration Declaration, handler http.Handler, options ...Option) (*Component, error) {
	if declaration.ID == "" || token == "" {
		return nil, errors.New("component requires an ID and token")
	}
	notifyURL, err := bus.HTTPURL(hub, extwire.ComponentNotifyPath)
	if err != nil {
		return nil, err
	}
	declaration.Prefixes = append([]string{}, declaration.Prefixes...)
	declaration.WSEvents = append([]string{}, declaration.WSEvents...)
	declaration.Capabilities = append([]string{}, declaration.Capabilities...)
	declaration.UIEntries = append([]UIEntry{}, declaration.UIEntries...)
	c := &Component{
		events:    declaration.WSEvents,
		handler:   cmp.Or(handler, http.NotFoundHandler()),
		notifyURL: notifyURL,
		client: bus.Client{
			Hub: hub, Token: token, StopWhenRevoked: true, StopWhenRejected: true, StopWhenSuperseded: true,
			HelloMethod: assistantwire.MethodHello,
			HelloParams: func() any { return declaration },
			OnHello: func(result json.RawMessage) error {
				var reply struct {
					Role string `json:"role"`
				}
				if err := json.Unmarshal(result, &reply); err != nil {
					return err
				}
				if reply.Role != bus.RoleComponent {
					return fmt.Errorf("%w: component requires a component token", bus.ErrRejected)
				}
				return nil
			},
		},
	}
	for _, option := range options {
		option(c)
	}
	return c, nil
}

// Broadcast sends a declared WebSocket event. Clients receive its type and payload fields.
func (c *Component) Broadcast(eventType string, payload any) error {
	if !slices.Contains(c.events, eventType) {
		return fmt.Errorf("component event %q was not declared", eventType)
	}
	return c.client.Notify(assistantwire.EventBroadcast, map[string]any{
		"message": map[string]any{"type": eventType, "payload": payload},
	})
}

// Notify asks the Hub to send an alert to the user's devices.
func (c *Component) Notify(ctx context.Context, notification NotifyRequest) (NotifyResult, error) {
	var result NotifyResult
	body, err := json.Marshal(notification)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.notifyURL, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+c.client.Token)
	req.Header.Set("Content-Type", "application/json")
	client := *cmp.Or(c.client.HTTPClient, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	response := io.LimitReader(resp.Body, 16<<10)
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(response)
		if detail := apierr.Describe(raw); detail != "" {
			return result, fmt.Errorf("hub notification (%d): %s", resp.StatusCode, detail)
		}
		return result, fmt.Errorf("hub notification: HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(response).Decode(&result)
	return result, err
}
