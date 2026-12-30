package pushburst

// HelloBuffer holds only live messages without a device ring entry. The caller
// serializes admission with ring replay and drains after queuing the hello ack.
// A nil buffer is a negotiated socket and sends directly.
type HelloBuffer struct {
	limit int
	held  [][]byte
}

func NewHelloBuffer(limit int) *HelloBuffer {
	return &HelloBuffer{limit: limit}
}

// Send keeps the newest notifications under the same bound as offline replay.
func (b *HelloBuffer) Send(msg []byte, queue func([]byte) bool) bool {
	if b == nil {
		return queue(msg)
	}
	if b.limit <= 0 {
		return false
	}
	if len(b.held) == b.limit {
		b.held[0] = nil
		b.held = b.held[1:]
	}
	b.held = append(b.held, msg)
	return true
}

func (b *HelloBuffer) Drain(queue func([]byte) bool) {
	if b == nil {
		return
	}
	for _, msg := range b.held {
		if !queue(msg) {
			break
		}
	}
	b.held = nil
}

// DeliveryFrame uses the same delivery ID for live delivery and ring replay.
func DeliveryFrame(id string, msg []byte, replay bool) []byte {
	if !replay || id == "" || len(msg) == 0 {
		return msg
	}
	head := `{"delivery_id":"` + id + `",`
	out := make([]byte, 0, len(head)+len(msg)-1)
	out = append(out, head...)
	return append(out, msg[1:]...)
}
