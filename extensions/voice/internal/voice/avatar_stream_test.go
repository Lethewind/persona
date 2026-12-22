package voice

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"
)

// F1 (docs/assistant/voice.md "Avatar"): a reply's lk.audio_stream goes to the avatar as fast as the TTS makes it.
// The SDK's own stream writer waits before every chunk for the one before it to be acknowledged, and delivered about
// 0.1x real time (6 s of 20 ms frames took about a minute on this same loopback pair); lkStream sends the same packets
// without that wait. Here a 6 s reply, written frame by frame as the TTS hands them over, crosses a real SCTP data
// channel (pion, as the SDK's engine uses) and is whole at the other end well under a second after its first write.
func TestAvatarStreamPushesFasterThanRealTime(t *testing.T) {
	send, got := reliablePair(t)
	st := &lkStream{pub: dcPublisher{send}, id: "stream-1", dest: []string{"persona-avatar-x"}}
	frame := taggedPCM(480, 7) // 20 ms of 24 kHz PCM16
	var want []byte
	began := time.Now()
	if err := st.open(24000); err != nil {
		t.Fatal(err)
	}
	for range 300 { // 6 s
		if err := st.write(frame); err != nil {
			t.Fatal(err)
		}
		want = append(want, frame...)
	}
	big := bytes.Repeat([]byte{1, 2}, lksdk.STREAM_CHUNK_SIZE) // one write above the chunk size is split
	if err := st.write(big); err != nil {
		t.Fatal(err)
	}
	want = append(want, big...)
	if err := st.close(); err != nil {
		t.Fatal(err)
	}
	var s receivedStream
	select {
	case s = <-got:
	case <-time.After(30 * time.Second):
		t.Fatal("the stream never arrived whole")
	}
	took := time.Since(began)
	t.Logf("6 s of PCM (and one %d-byte write) pushed and received in %v", len(big), took)
	if took >= time.Second {
		t.Fatalf("a 6 s reply took %v to reach the avatar: the stream writer waits on acknowledgements again", took)
	}
	h := s.header
	if h.GetTopic() != lkAudioTopic || h.GetAttributes()["sample_rate"] != "24000" || h.GetAttributes()["num_channels"] != "1" ||
		h.GetByteHeader() == nil || h.GetStreamId() != "stream-1" {
		t.Fatalf("header %v", h)
	}
	if !bytes.Equal(s.data, want) {
		t.Fatalf("got %d bytes, want %d", len(s.data), len(want))
	}
	if s.chunks != 300+2 || !s.ordered {
		t.Fatalf("%d chunks, in order %v", s.chunks, s.ordered)
	}
}

// dcPublisher publishes into a pion data channel what the SDK's PublishDataPacket would: the packet's protobuf.
type dcPublisher struct{ dc *webrtc.DataChannel }

func (p dcPublisher) PublishDataPacket(pck lksdk.DataPacket, _ ...lksdk.DataPublishOption) error {
	b, err := proto.Marshal(pck.ToProto())
	if err != nil {
		return err
	}
	return p.dc.Send(b)
}

// receivedStream is one byte stream as the avatar's side reassembles it.
type receivedStream struct {
	header  *livekit.DataStream_Header
	data    []byte
	chunks  int
	ordered bool
}

// reliablePair is an ordered, reliable data channel (the SDK's "_reliable") between two peer connections in this
// process over loopback; the stream that arrives on it whole (header, chunks, trailer) comes on the channel.
func reliablePair(t *testing.T) (*webrtc.DataChannel, <-chan receivedStream) {
	t.Helper()
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))
	a, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	out := make(chan receivedStream, 1)
	var mu sync.Mutex
	s := receivedStream{ordered: true}
	b.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			var p livekit.DataPacket
			if proto.Unmarshal(m.Data, &p) != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch v := p.Value.(type) {
			case *livekit.DataPacket_StreamHeader:
				s.header = v.StreamHeader
			case *livekit.DataPacket_StreamChunk:
				if v.StreamChunk.GetChunkIndex() != uint64(s.chunks) {
					s.ordered = false
				}
				s.chunks++
				s.data = append(s.data, v.StreamChunk.GetContent()...)
			case *livekit.DataPacket_StreamTrailer:
				out <- s
			}
		})
	})
	ordered := true
	dc, err := a.CreateDataChannel("_reliable", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		t.Fatal(err)
	}
	open := make(chan struct{})
	dc.OnOpen(func() { close(open) })
	a.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			_ = b.AddICECandidate(c.ToJSON())
		}
	})
	b.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			_ = a.AddICECandidate(c.ToJSON())
		}
	})
	offer, err := a.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	if err := b.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := b.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	if err := a.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-open:
	case <-time.After(20 * time.Second):
		t.Fatal("the data channel never opened over loopback")
	}
	return dc, out
}
