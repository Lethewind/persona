package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// StopLossCreateRequest is the body for POST /api/v1/assistant/stoploss.
type StopLossCreateRequest struct {
	ID         proto.StopLossDirectiveID `json:"id,omitempty"`
	Scope      proto.StopLossScope       `json:"scope"`
	Target     string                    `json:"target"`
	Action     proto.StopLossAction      `json:"action"`
	Reason     string                    `json:"reason,omitempty"`
	TTLSeconds int64                     `json:"ttl_seconds,omitempty"`
	ExpiresAt  time.Time                 `json:"expires_at,omitzero"`
}

// StopLossListResponse is the response body for GET /api/v1/assistant/stoploss.
type StopLossListResponse struct {
	Revision int64                     `json:"revision"`
	Items    []proto.StopLossDirective `json:"items"`
}

// StopLossMutateResponse is the response body for POST /api/v1/assistant/stoploss
// and DELETE /api/v1/assistant/stoploss/{id}.
type StopLossMutateResponse struct {
	Revision    int64                   `json:"revision"`
	Directive   proto.StopLossDirective `json:"directive"`
	Interrupted int                     `json:"interrupted,omitempty"`
	Cancelled   int                     `json:"cancelled,omitempty"`
}

var stopLossRoutes = []string{
	"GET /api/v1/assistant/stoploss",
	"POST /api/v1/assistant/stoploss",
	"DELETE /api/v1/assistant/stoploss/{id}",
}

func init() { Routes = append(Routes, stopLossRoutes...) }
