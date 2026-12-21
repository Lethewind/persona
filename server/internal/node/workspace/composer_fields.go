package workspace

// ComposerLegacyFields are the request fields the v2 worktree composer must
// reject: legacy branch/path creation is available only to old clients and
// terminal hosts, never through the composer contract.
var ComposerLegacyFields = []string{
	"name", "branch_override", "base_ref", "no_parent", "note",
	"sparse_preset_id", "source_id", "source_url",
}

// HasComposerLegacyField reports whether raw JSON object keys contain one of
// the legacy composer fields. The caller decodes the object first so duplicate
// or non-object payloads are handled by the request decoder.
func HasComposerLegacyField(keys map[string]struct{}) (string, bool) {
	for _, key := range ComposerLegacyFields {
		if _, present := keys[key]; present {
			return key, true
		}
	}
	return "", false
}
