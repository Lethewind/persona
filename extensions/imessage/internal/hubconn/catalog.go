package hubconn

// catalog.go is the package's port of the subscription catalog half of the built-in hub Remote
// (server/internal/modules/imessage/persona.go and server/internal/connector/catalog.go at the commit pinned in
// ../../port.json, S=7f4f1e1a3b). connector.catalog.list declares one source "imessage" (the connector's fixed
// Chinese name "信息") with the three read tools under their short names (the "imessage_" prefix trimmed, all
// read_only) plus inbox_things, the catalog-only tool that answers the Inbox rows through the same rows/thing
// computation the Watch loop feeds connector.inbox.collect with (#6317). connector.catalog.call admits only tools
// present in the current read-only catalog (anything missing or not read-only answers not_read_only, exactly as the
// host's connector.CallCatalog does), serves inbox_things from a fresh rows pass, and routes chats/read/search to
// the same ToolCall JSON answers the assistant tools use.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// connectorName is the connector's display name the manifest contributes and the built-in Remote.Name() returned;
// the catalog source carries it (the status Account/Via instead use the picked Mac's display name).
const connectorName = "信息"

// catalogToolInboxThings is the port of the prompts.Tool("imessage_inbox_things") definition at S (the rendered
// description and empty-object schema recorded in testdata/parity/hub/catalog.json). It is a catalog tool only: it
// is not one of the assistant's tools.list names.
var catalogToolInboxThings = wire.ConnectorCatalogTool{
	Name: "inbox_things",
	Description: "The Inbox rows of the user's newest iMessage / SMS conversations (those of the last week), as Persona's Inbox gets them: " +
		"one a conversation, with who it is, whether it is a group, the last messages of an unread one, whether it is read or the user wrote last, " +
		"and the link that opens it in Messages. For a subscription that brings iMessage into the Inbox; to read conversations use imessage_chats and imessage_read.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	ReadOnly:    true,
}

// CatalogList is connector.catalog.list: the derived catalog the built-in Remote.Catalog returned and the host's
// connector.ReadCatalog validated. The three read tools come from the embedded rendered list with the id prefix
// trimmed; inbox_things is appended last, matching the golden tool order.
func (c *Conn) CatalogList(_ context.Context) (wire.ConnectorCatalog, error) {
	src := wire.ConnectorCatalogSource{
		ID:    imessagewire.ID,
		Name:  connectorName,
		Tools: make([]wire.ConnectorCatalogTool, 0, len(embeddedTools)+1),
	}
	for _, t := range embeddedTools {
		src.Tools = append(src.Tools, wire.ConnectorCatalogTool{
			Name:        strings.TrimPrefix(t.Name, imessagewire.ID+"_"),
			Description: t.Description,
			InputSchema: t.InputSchema,
			ReadOnly:    true,
		})
	}
	src.Tools = append(src.Tools, catalogToolInboxThings)
	catalog := wire.ConnectorCatalog{Sources: []wire.ConnectorCatalogSource{src}}
	if err := wire.CheckConnectorCatalog(catalog); err != nil {
		return wire.ConnectorCatalog{}, err
	}
	return catalog, nil
}

// CatalogCall is connector.catalog.call. It re-reads the current catalog for admission before dispatching, as the
// host's connector.CallCatalog does; the returned string is the JSON answer the protocol puts in CallResult.Text
// (the subscription service parses it).
func (c *Conn) CatalogCall(ctx context.Context, q wire.ConnectorCatalogCallParams) (string, error) {
	catalog, err := c.CatalogList(ctx)
	if err != nil {
		return "", err
	}
	_, readOnly, found := catalogAdmission(catalog, q.Source, q.Tool)
	if !found || !readOnly {
		return "", notReadOnlyError()
	}
	if len(q.Args) == 0 {
		q.Args = json.RawMessage(`{}`)
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(q.Args, &args); err != nil || args == nil {
		return "", errors.New("catalog.call args must be an object")
	}

	if q.Tool == catalogToolInboxThings.Name {
		return c.catalogInboxThings(ctx)
	}
	// The three read tools: the catalog uses the short name; the tool surface uses the full "<id>_<name>" one and
	// returns the same CallJSON payload the built-in subscriptions received.
	_, data, err := c.ToolCall(ctx, imessagewire.ID+"_"+q.Tool, q.Args)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// catalogInboxThings answers the inbox_things subscription with a fresh rows pass — the same computation the
// Watch loop uses to keep Collect's memory — and marshals {"things": [...]}, exactly as Remote.CatalogCall did.
func (c *Conn) catalogInboxThings(ctx context.Context) (string, error) {
	things, _, err := c.rows(ctx)
	if err != nil {
		if errors.Is(err, ErrNotHanded) {
			c.setHandedOff()
			return "", errors.New(errNotHandedText)
		}
		return "", errors.New(c.explain(err))
	}
	if things == nil {
		things = []wire.ConnectorInboxThing{}
	}
	out, err := json.Marshal(map[string]any{"things": things})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// catalogAdmission finds the named source/tool in a catalog and reports whether the tool is read-only.
func catalogAdmission(catalog wire.ConnectorCatalog, source, tool string) (wire.ConnectorCatalogTool, bool, bool) {
	for _, s := range catalog.Sources {
		if s.ID != source {
			continue
		}
		for _, t := range s.Tools {
			if t.Name == tool {
				return t, t.ReadOnly, true
			}
		}
	}
	return wire.ConnectorCatalogTool{}, false, false
}

// notReadOnlyError is the wire-coded refusal the host's connector.notReadOnly returned at S
// (rpc.Error{Code: "not_read_only", Message: "The source and tool must be in the read-only catalog"}).
func notReadOnlyError() error {
	return &ext.Error{Code: wire.ConnectorErrorCodeNotReadOnly, Message: "The source and tool must be in the read-only catalog"}
}

func (c *Conn) handleCatalogList(ctx context.Context) (any, error) {
	return c.CatalogList(ctx)
}

func (c *Conn) handleCatalogCall(ctx context.Context, params json.RawMessage) (any, error) {
	var p wire.ConnectorCatalogCallParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &ext.Error{Code: "invalid_params", Message: "catalog.call: " + err.Error()}
		}
	}
	text, err := c.CatalogCall(ctx, p)
	if err != nil {
		return nil, err
	}
	return wire.ConnectorCallResult{Text: text}, nil
}
