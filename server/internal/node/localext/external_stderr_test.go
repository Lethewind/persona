package localext

import "testing"

func TestAdapterStderrCodeMatrix(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		{"adapter_source_options_ignored", ""},
		{"  adapter_revision_mismatch  ", "adapter_revision_mismatch"},
		{"adapter_unavailable", "adapter_unavailable"},
		{"adapter_timeout", "adapter_timeout"},
		{"some raw internal diagnostic with secrets", "adapter_unavailable"},
		{"", "adapter_unavailable"},
	}
	for _, tc := range cases {
		if got := AdapterStderrCode(tc.line); got != tc.want {
			t.Errorf("AdapterStderrCode(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}
