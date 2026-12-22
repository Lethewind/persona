package connector

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
)

// Catalog is a connector with a subscribable, read-only tool catalog (connector.catalog.list / catalog.call).
// Short tool names are specific to one source; the protocol contribution supplies the connector id.
type Catalog interface {
	CatalogTools() []proto.Tool
	CatalogCall(ctx context.Context, tool string, args json.RawMessage) (string, error)
}

// Recall is a connector that can take back a message it sent as the user. Only recall.can and recall.do use it; the
// hub asks separately and the user confirms on their own device.
type Recall interface {
	CanRecall(action string) bool
	Recall(ctx context.Context, action, ref string, target json.RawMessage) error
}

// ErrUnknownCatalogTool refuses a name outside the source's read-only catalog.
var ErrUnknownCatalogTool = errors.New("unknown catalog tool")

// Recall outcome classes. The extension maps an error to the protocol's closed outcome set; anything else is a
// refusal with one sentence for people.
var (
	ErrRecallCannot      = errors.New("not recallable")
	ErrRecallUnknown     = errors.New("recall outcome unknown")
	ErrRecallUnavailable = errors.New("recall unavailable")
)
