package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

// CatalogTools exposes only the four read tools, under their full names; the protocol layer strips the connector
// prefix for catalog.list. The hidden CI snapshot is not a model-facing catalog tool.
func (c *Connector) CatalogTools() []proto.Tool {
	out := make([]proto.Tool, 0, len(readTools))
	for _, n := range readTools {
		t := toolPrompt(n)
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

// CatalogCall runs one short catalog tool name. Only an exact read tool is accepted.
func (c *Connector) CatalogCall(ctx context.Context, tool string, args json.RawMessage) (string, error) {
	name := "github_" + tool
	if !slices.Contains(readTools, name) {
		return "", fmt.Errorf("%w: %q", connector.ErrUnknownCatalogTool, tool)
	}
	request := readtools.Request(func(ctx context.Context, method, path string, hdr http.Header, out any) (int, http.Header, error) {
		return c.request(ctx, method, path, hdr, nil, out)
	})
	raw, found, err := request.CallJSON(ctx, name, args, ValidRepo)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: %q", connector.ErrUnknownCatalogTool, tool)
	}
	return string(raw), nil
}
