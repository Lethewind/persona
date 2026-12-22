package httpauth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestCredentialPrecedenceAndForwarding(t *testing.T) {
	bearer := strings.Repeat("a", 40)
	socket := strings.Repeat("b", 40)
	query := strings.Repeat("c", 40)
	signature := "v1.claims." + strings.Repeat("d", 40)
	protocol := "persona-auth." + base64.RawURLEncoding.EncodeToString([]byte(socket))
	for _, test := range []struct {
		name, header, protocol, query string
		token, presented              string
		signed                        bool
	}{
		{"bearer before socket", "Bearer " + bearer, protocol, "sig=" + signature, bearer, bearer, false},
		{"socket before signature", "", protocol, "sig=" + signature, socket, socket, false},
		{"encoded signature before query", "", "", "%73ig=" + signature + "&token=" + query, "", signature, true},
		{"empty signature blocks query", "", "", "sig&token=" + query, "", "", true},
		{"ambiguous signature", "", "", "sig=" + signature + "&sig=" + signature, "", "", true},
		{"empty socket blocks query", "", "persona-auth.", "token=" + query, "", "", false},
		{"invalid socket blocks query", "", "persona-auth.!", "token=" + query, "", "", false},
		{"duplicate socket blocks query", "", protocol + ", " + protocol, "token=" + query, "", "", false},
		{"query only", "", "", "token=" + query, query, query, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/ws?"+test.query, nil)
			request.Header.Set("Authorization", test.header)
			request.Header.Set("Upgrade", "websocket")
			request.Header.Set("Sec-WebSocket-Protocol", "persona, "+test.protocol)
			request.Header.Set(extwire.HeaderManagerProof, "private")
			token, signed, cleaned := Credential(request)
			if token != test.token || signed != test.signed || PresentedCredential(request) != test.presented {
				t.Fatalf("center token %q, signed %t, member credential %q", token, signed, PresentedCredential(request))
			}
			proof, downstream := TakeManagerProof(cleaned)
			if proof != "private" || downstream.Header.Get(extwire.HeaderManagerProof) != "" || strings.Contains(downstream.Header.Get("Sec-WebSocket-Protocol"), "persona-auth.") {
				t.Fatalf("unexpected forwarded headers: %v", downstream.Header)
			}
			if request.Header.Get(extwire.HeaderManagerProof) != "private" || request.Header.Get("Sec-WebSocket-Protocol") != "persona, "+test.protocol {
				t.Fatal("authentication modified the original request")
			}
		})
	}
}

func TestMemberMovesOnlySocketCredentialsForOlderCenters(t *testing.T) {
	token := strings.Repeat("a", 40)
	for _, test := range []struct {
		path, authorization string
		move                bool
	}{
		{"/api/v1/ws", "", true},
		{"/api/v1/ws/", "", false},
		{"/api/v1/ws", "Bearer existing", false},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Authorization", test.authorization)
		request.Header.Set("Upgrade", "websocket")
		request.Header.Set("Sec-WebSocket-Protocol", "persona, persona-auth."+base64.RawURLEncoding.EncodeToString([]byte(token)))
		forward, protocol := WSAuthForCenter(request)
		if test.move {
			if protocol != "persona" || forward.Header.Get("Authorization") != "Bearer "+token || forward.Header.Get("Sec-WebSocket-Protocol") != "persona" {
				t.Fatalf("unexpected center handshake: %q, %v", protocol, forward.Header)
			}
		} else if forward != request || protocol != "" {
			t.Fatalf("rewrote %s with authorization %q", test.path, test.authorization)
		}
	}
}
