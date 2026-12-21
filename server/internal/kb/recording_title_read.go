package kb

// The read path of recording_title.go: Core, with or without the recording module (docs/plans/plan-kb-recording-port.md,
// section 1; docs/architecture/core-and-modules.md "Recording").

import (
	"encoding/json"
)

// metaWithNameSource is a recording's meta.json (detail.meta) with name_source, where its name comes from (#8873);
// as it is when it is named only by when it started.
func metaWithNameSource(raw []byte) []byte {
	var r Recording
	if json.Unmarshal(raw, &r) != nil {
		return raw
	}
	src := r.NameSource()
	var meta map[string]json.RawMessage
	if src == "" && r.DateOnly() == "" || json.Unmarshal(raw, &meta) != nil || meta == nil {
		return raw
	}
	if src != "" {
		meta["name_source"], _ = json.Marshal(src)
	}
	if date := r.DateOnly(); date != "" {
		meta["date_only"], _ = json.Marshal(date)
	}
	out, err := json.Marshal(meta)
	if err != nil {
		return raw
	}
	return out
}

// PromptMeta omits placeholder clocks from model input while preserving the
// original timestamps on the recording detail API.
func PromptMeta(kind string, raw []byte) []byte {
	if kind != KindRecording {
		return raw
	}
	r := dateOnlyRecording(raw)
	if r == nil {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	delete(fields, "started_at")
	delete(fields, "ended_at")
	fields["date_only"], _ = json.Marshal(r.DateOnly())
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return raw
	}
	return out
}
