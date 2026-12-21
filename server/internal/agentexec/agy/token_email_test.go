package agy

import (
	"encoding/base64"
	"testing"
)

func TestTokenEmail(t *testing.T) {
	keyring := KeyringPrefix + base64.StdEncoding.EncodeToString([]byte(`{"id_token_email":"bob@example.com","token":{"refresh_token":"r"}}`))
	for name, tc := range map[string]struct{ text, want string }{
		"file token":         {`{"id_token_email":" alice@example.com ","token":{"refresh_token":"r"}}`, "alice@example.com"},
		"keyring token":      {keyring, "bob@example.com"},
		"no email":           {`{"token":{"refresh_token":"r"}}`, ""},
		"null email":         {`{"id_token_email":null}`, ""},
		"empty":              {"  ", ""},
		"not json":           {"opaque", ""},
		"bad keyring base64": {KeyringPrefix + "%%%", ""},
	} {
		if got := TokenEmail(tc.text); got != tc.want {
			t.Errorf("%s: TokenEmail = %q, want %q", name, got, tc.want)
		}
	}
	// ParseToken keeps its identities after sharing the keyring decoding with TokenEmail.
	if id, valid := ParseToken(KeyringPrefix + "%%%"); valid || id != "content:"+SignInDigest(KeyringPrefix+"%%%") {
		t.Errorf("undecodable keyring token = %q, %t", id, valid)
	}
	if id, valid := ParseToken(keyring); !valid || id != "account:"+SignInDigest("bob@example.com")+":"+SignInDigest("r") {
		t.Errorf("keyring token = %q, %t", id, valid)
	}
}
