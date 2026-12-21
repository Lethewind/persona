package modelpool

import "encoding/json"

// Port boundaries carry json.RawMessage (rpc.Error.Data / peer.Call wire shape);
// these unexported closed documents keep this package free of map[string]any.

func rawJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// boolPtr keeps an explicit false alive under omitempty.
func boolPtr(v bool) *bool { return &v }

// refusalData is the detail bag a modes refusal varies; node's refusal projects delivered on top.
type refusalData struct {
	Delivered string `json:"delivered,omitempty"`
	Dialog    string `json:"dialog,omitempty"`
	Retryable *bool  `json:"retryable,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type procControlRequest struct {
	Subtype  string        `json:"subtype"`
	Mode     string        `json:"mode,omitempty"`
	Settings *flagSettings `json:"settings,omitempty"`
}

// flagSettings.EffortLevel nil serializes as null (auto).
type flagSettings struct {
	EffortLevel any `json:"effortLevel"`
}
