package workspace

import "testing"

func TestHasComposerLegacyField(t *testing.T) {
	for _, key := range ComposerLegacyFields {
		if _, ok := HasComposerLegacyField(map[string]struct{}{key: {}}); !ok {
			t.Errorf("legacy field %q not detected", key)
		}
	}
	if key, ok := HasComposerLegacyField(map[string]struct{}{
		"kind": {}, "workspace_id": {}, "composer": {}, "auto_name": {},
	}); ok {
		t.Errorf("allowed composer field reported as legacy: %q", key)
	}
	if _, ok := HasComposerLegacyField(map[string]struct{}{}); ok {
		t.Error("empty object must not carry a legacy field")
	}
}
