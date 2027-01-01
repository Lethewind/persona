package streams

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
)

// relayedData is a tunnel's data frame as the hub relays it: what dataParams writes, its members in name order.
func relayedData(id string, size int) []byte {
	return fmt.Appendf(nil, `{"data":"%s","id":"%s"}`, base64.StdEncoding.EncodeToString(make([]byte, size)), id)
}

func TestRelayedDataSkipsReflection(t *testing.T) {
	for _, size := range []int{1, 1 << 10, chunk / 2, chunk, chunk + 1} {
		var p dataMsg
		if !decodePayload(EventData, relayedData("net-1", size), &p) || p.ID != "net-1" || !bytes.Equal(p.Data, make([]byte, size)) {
			t.Errorf("%d bytes: id %q, %d bytes of data", size, p.ID, len(p.Data))
		}
	}
}

// Whatever the frame, in whichever order, it reads as encoding/json reads it.
func TestDataFramesReadAsJSON(t *testing.T) {
	for _, raw := range []string{
		`{"data":"QUI=","id":"a"}`, `{"id":"a","data":"QUI="}`,
		`{"data":"","id":"a"}`, `{"id":"a","data":""}`,
		`{"data":"QUI=","id":""}`, `{"id":"","data":"QUI="}`,
		`{"data":"QUI=","id":"a\"b"}`, `{"id":"a\"b","data":"QUI="}`,
		`{"data":"QUI=","id":"\u0061"}`, `{"data":"QUI=","id":"é"}`, "{\"data\":\"QUI=\",\"id\":\"\xff\"}",
		`{"data":"QUI\u003d","id":"a"}`, `{"data":"QU\nI=","id":"a"}`, "{\"data\":\"QU\nI=\",\"id\":\"a\"}",
		`{"data":"QUI","id":"a"}`, `{"data":"Q*I=","id":"a"}`, `{"data":null,"id":"a"}`,
		`{"data":"QUI=","id":"a","id":"b"}`, `{"data":"QUI=","data":"QUE=","id":"a"}`, `{"data":"QUI=","id":"a","data":"QUE="}`,
		`{"data":"QUI=","id":"a","error":"gone"}`, `{"data":"QUI=","id":"a","abort":true}`, `{"data":"QUI=","n":3,"id":"a"}`,
		`{"id":"a","error":"x","data":"QUI="}`, `{"id":"a","data":"QUI=","error":"gone"}`, `{"id":"a","n":3}`, `{"data":"QUI=","id":"a","n":3}`,
		`{"data":"QUI=","id":"a"} `, `{"data":"QUI=","id":"a"}x`, `{"data":"QUI=","id":"a"`, `{"data":"QUI="}`, `{"data":"}`, `{"id":"}`, `"}`,
		`{"id":"a","n":3}"}`, `{"id":"a","data":"QUI=`, `{"id":"a"QUI="}`, `QUI=","id":"a"}`, "{\"data\":\"QUI=\",\"id\":\"\x1f\"}",
	} {
		for _, event := range []string{EventData, EventAck} {
			var got, want dataMsg
			ok := decodeMessage(event, []byte(raw), &got)
			if valid := json.Unmarshal([]byte(raw), &want) == nil; ok != valid {
				t.Errorf("%s %s: read = %t, want %t", event, raw, ok, valid)
			} else if ok && (got.ID != want.ID || !bytes.Equal(got.Data, want.Data) || got.N != want.N || got.Err != want.Err || got.Abort != want.Abort) {
				t.Errorf("%s %s: %+v, want %+v", event, raw, got, want)
			}
		}
	}
}

func BenchmarkDataFrameDecode(b *testing.B) {
	const id = "net-0123456789abcdef"
	for _, size := range []int{64, 1 << 10, chunk / 2, chunk} {
		sent, _ := json.Marshal(dataMsg{ID: id, Data: make([]byte, size)})
		for _, f := range []struct {
			order string
			raw   []byte
		}{{"sent", sent}, {"relayed", relayedData(id, size)}} {
			b.Run(fmt.Sprintf("%s/%d", f.order, size), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(size))
				for b.Loop() {
					var p dataMsg
					if !decodeMessage(EventData, f.raw, &p) {
						b.Fatal("not read")
					}
					releaseChunk(p.Data)
				}
			})
		}
	}
}
