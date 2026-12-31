package db

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestEncodeRawMemberMapMatchesJSONMarshal(t *testing.T) {
	cases := []struct {
		name string
		in   map[string][]byte
	}{
		{name: "empty", in: map[string][]byte{}},
		{name: "single_object", in: map[string][]byte{
			"todo_1": []byte(`{"stage":"review","round":2}`),
		}},
		{name: "special_keys_and_empty_values", in: map[string][]byte{
			`key"with\quotes`:    []byte(`{"ok":true}`),
			"key\nnewline":       []byte("   "),
			"key_empty":          nil,
			"unicode_键":          []byte(`[1,2,"three"]`),
			"html<tag>&amp":      []byte(`"plain"`),
			"ctrl\x00\x07\x1b\t": []byte(`42`),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := encodeRawMemberMap(tc.in)
			if err != nil {
				t.Fatalf("encodeRawMemberMap error: %v", err)
			}
			if !json.Valid(got) {
				t.Fatalf("invalid JSON: %s", got)
			}
			var decodedGot, decodedWant map[string]any
			if err := json.Unmarshal(got, &decodedGot); err != nil {
				t.Fatalf("unmarshal got: %v (%s)", err, got)
			}
			wantMap := make(map[string]json.RawMessage, len(tc.in))
			for k, v := range tc.in {
				if len(v) == 0 || !json.Valid(v) {
					wantMap[k] = json.RawMessage("null")
				} else {
					wantMap[k] = json.RawMessage(v)
				}
			}
			wantBytes, err := json.Marshal(wantMap)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(wantBytes, &decodedWant); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decodedGot, decodedWant) {
				t.Fatalf("decoded mismatch:\n got: %#v\nwant: %#v", decodedGot, decodedWant)
			}
		})
	}
}
