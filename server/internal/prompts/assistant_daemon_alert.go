package prompts

import "encoding/json"

// DaemonAlert is one local program's observation. Source, Key, Title, Body and State are untrusted: they are encoded
// as one JSON object and must never be interpreted as owner-authored instructions.
type DaemonAlert struct {
	Source   string
	Key      string
	Title    string
	Body     string
	State    string
	Severity string
}

type daemonAlertPayload struct {
	Source string `json:"source"`
	Key    string `json:"key"`
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"`
	State  string `json:"state,omitempty"`
}

// RenderDaemonAlert writes the model-facing untrusted-observation envelope for a local daemon alert.
func RenderDaemonAlert(e DaemonAlert) string {
	data, err := json.Marshal(daemonAlertPayload{e.Source, e.Key, e.Title, e.Body, e.State})
	if err != nil {
		panic(err) // only strings
	}
	return render("assistant/daemon_alert", struct{ Severity, Data string }{e.Severity, string(data)})
}
