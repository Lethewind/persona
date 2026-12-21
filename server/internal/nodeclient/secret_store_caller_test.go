package nodeclient

import "testing"

func TestMCPCallParamsDoesNotImplicitlyAttestSecretStore(t *testing.T) {
	req := Request{Name: "secret_store", SessionID: "agent-1"}
	params := req.MCPCallParams("agent-1", false, false, "")
	if _, ok := params["verified_secret_store_caller"]; ok {
		t.Fatal("the generic serializer must not invent caller verification")
	}
}
