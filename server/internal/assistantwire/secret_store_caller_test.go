package assistantwire

import "testing"

// The node's two call sites (cli.call's LocalToolCallParams, mcp.call's MarkVerifiedSecretStoreCaller) attest only a
// secret_store call of a caller the node bound itself: never an assistant conversation, a guest, a desktop app, or
// another tool.
func TestSecretStoreAttestationOnlyForANodeBoundAgent(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		tool                      string
		assistant, guest, desktop bool
		want                      bool
	}{
		{name: "agent", tool: "secret_store", want: true},
		{name: "assistant", tool: "secret_store", assistant: true},
		{name: "guest", tool: "secret_store", guest: true},
		{name: "desktop", tool: "secret_store", desktop: true},
		{name: "other tool", tool: "onepassword_vaults"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mcp := map[string]any{}
			MarkVerifiedSecretStoreCaller(mcp, tc.tool, tc.assistant, tc.guest, tc.desktop)
			if got := mcp["verified_secret_store_caller"] == true; got != tc.want {
				t.Fatalf("mcp.call attestation = %v, want %v", got, tc.want)
			}
			if tc.desktop {
				return // cli.call has no desktop caller
			}
			cli := LocalToolCallParams(tc.tool, nil, "agent-1", tc.assistant, tc.guest)
			if got := cli["verified_secret_store_caller"] == true; got != tc.want {
				t.Fatalf("cli.call attestation = %v, want %v", got, tc.want)
			}
			if cli["assistant"] != tc.assistant || cli["guest"] != tc.guest || cli["session_id"] != "agent-1" {
				t.Fatalf("cli.call envelope = %+v", cli)
			}
		})
	}
}
