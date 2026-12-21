package localext

import "strings"

// AdapterStderrCode classifies one last stderr line from a native adapter into
// the stable refusal code the node surfaces. The ignored source-options notice
// is not a failure; an unknown line is treated as an unavailable adapter so a
// raw diagnostic never reaches the conversation or logs.
func AdapterStderrCode(line string) string {
	switch strings.TrimSpace(line) {
	case "adapter_source_options_ignored":
		return ""
	case "adapter_disabled", "adapter_scope_required", "adapter_sandbox_unsupported", "adapter_probe_unsupported", "adapter_busy",
		"adapter_protocol_unsupported", "adapter_runtime_unsupported", "adapter_purpose_unsupported",
		"adapter_platform_unsupported", "adapter_config_conflict", "adapter_credentials_missing",
		"adapter_target_not_found", "adapter_model_not_found", "adapter_revision_mismatch",
		"adapter_timeout", "adapter_inventory_invalid", "adapter_unavailable":
		return strings.TrimSpace(line)
	default:
		return "adapter_unavailable"
	}
}
