package pushburst

import (
	"slices"
	"testing"
)

func TestHelloBufferPreservesOrderAcrossAck(t *testing.T) {
	var got []string
	send := func(b []byte) bool {
		got = append(got, string(b))
		return true
	}
	hold := NewHelloBuffer(2)
	for _, title := range []string{"oldest", "before", "during"} {
		hold.Send([]byte(title), send)
	}
	if len(got) != 0 {
		t.Fatal("event overtook client_hello_ack")
	}
	send([]byte("ack"))
	hold.Drain(send)
	hold.Drain(send)
	hold = nil
	hold.Send([]byte("after"), send)
	if !slices.Equal(got, []string{"ack", "before", "during", "after"}) {
		t.Fatalf("delivery order = %v", got)
	}
}

func TestDeliveryFrameNegotiatedReplay(t *testing.T) {
	msg := []byte(`{"type":"notify"}`)
	want := `{"delivery_id":"same","type":"notify"}`
	if string(DeliveryFrame("same", msg, true)) != want || string(DeliveryFrame("same", msg, false)) != string(msg) {
		t.Fatal("delivery id was lost or sent to a legacy client")
	}
}

func TestHelloBufferDrainsOnceOnBackpressure(t *testing.T) {
	hold := NewHelloBuffer(2)
	calls := 0
	slow := func([]byte) bool {
		calls++
		return false
	}
	hold.Send([]byte("one"), slow)
	hold.Send([]byte("two"), slow)
	hold.Drain(slow)
	hold.Drain(slow)
	if calls != 1 {
		t.Fatalf("got %d writes on a closed socket", calls)
	}
}
