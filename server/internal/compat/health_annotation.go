package compat

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// HealthSnapshotTools are the tools that answer from the iPhone's on-disk snapshots while it is
// locked: the daily summary (#7677) and the samples and sources of the types
// phone_health_watch keeps current (#13740).
var HealthSnapshotTools = map[string]bool{
	"phone_health_summary": true,
	"phone_health_samples": true,
	"phone_health_sources": true,
}

// AnnotateHealthSnapshot makes the locked-phone fallback explicit to callers: when the iPhone
// answered a HealthSnapshotTools call from its on-disk snapshot, the JSON already carries
// "source":"snapshot" and "as_of", and the hub prepends a plain-text note saying so. The JSON
// content itself is untouched, so callers that read the existing fields keep working. Everything
// else (live answers, errors, other tools) passes through.
func AnnotateHealthSnapshot(name string, result proto.ToolResult) proto.ToolResult {
	if !HealthSnapshotTools[name] || result.IsError || len(result.Content) == 0 {
		return result
	}
	var payload struct {
		Source string `json:"source"`
		AsOf   string `json:"as_of"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &payload); err != nil {
		return result
	}
	if payload.Source != "snapshot" {
		return result
	}
	note := fmt.Sprintf("Health data from the iPhone's on-device snapshot (as_of=%s): the device is locked, "+
		"so these are the values last saved while it was unlocked, not live HealthKit readings.", payload.AsOf)
	// TextResult builds the content inside the proto package: a `Type: "text"` literal in the hub's
	// own files would be mistaken for an app message type by the broadcast-type scanner test.
	noteContent := proto.TextResult(note, false).Content
	result.Content = append(noteContent, result.Content...)
	return result
}
