package voice

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

// The byte layouts docs/assistant/voice.md "Avatar" gives the app: the /ws Opus frame and the /avatar/ws video frame.
func TestAvatarFrameLayouts(t *testing.T) {
	pkt := []byte{0x78, 1, 2, 3}
	f := opusFrame(7, 1234567*time.Microsecond, pkt)
	if len(f) != avatarOpusHeader+len(pkt) || f[0] != 0x02 || binary.BigEndian.Uint32(f[1:5]) != 7 ||
		binary.BigEndian.Uint64(f[5:13]) != 1234567 || !bytes.Equal(f[13:], pkt) {
		t.Fatalf("opus frame % x", f)
	}
	au := []byte{0, 0, 0, 1, 0x65, 9}
	v := videoFrame(3, true, 40*time.Millisecond, au)
	if len(v) != avatarVideoHeader+len(au) || v[0] != 0x11 || v[1] != 0x01 || binary.BigEndian.Uint32(v[2:6]) != 3 ||
		binary.BigEndian.Uint64(v[6:14]) != 40000 || !bytes.Equal(v[14:], au) {
		t.Fatalf("video frame % x", v)
	}
	if d := videoFrame(0, false, -time.Millisecond, au); d[1] != 0 || binary.BigEndian.Uint64(d[6:14]) != 0 {
		t.Fatalf("delta frame or negative pts: % x", d[:14])
	}
}

// An Opus packet's length comes from its TOC byte (RFC 6716 3.1).
func TestOpusDuration(t *testing.T) {
	for _, tc := range []struct {
		pkt  []byte
		want time.Duration
	}{
		{[]byte{0x78}, 20 * time.Millisecond},       // config 15 (hybrid FB 20 ms), one frame (the usual WebRTC packet)
		{[]byte{0xf8}, 20 * time.Millisecond},       // config 31 (CELT FB 20 ms)
		{[]byte{0x08}, 20 * time.Millisecond},       // config 1 (SILK NB 20 ms)
		{[]byte{0x18}, 60 * time.Millisecond},       // config 3 (SILK NB 60 ms)
		{[]byte{0x79}, 40 * time.Millisecond},       // two frames of 20 ms
		{[]byte{0x7b, 0x03}, 60 * time.Millisecond}, // code 3, three frames
		{[]byte{0x83}, 0},                           // code 3 without its count byte
		{[]byte{0xe0}, 2500 * time.Microsecond},     // config 28 (CELT 2.5 ms)
		{nil, 0},
	} {
		if got := opusDuration(tc.pkt); got != tc.want {
			t.Errorf("% x: %v, want %v", tc.pkt, got, tc.want)
		}
	}
	if pcmBytes(20*time.Millisecond, 24000) != 960 || pcmBytes(0, 24000) != 0 {
		t.Fatal("pcmBytes")
	}
}

// Access units go to the app with 4-byte start codes; a keyframe always begins with an SPS and a PPS (its own, else
// the last the track sent), and one with none known yet is not sent.
func TestH264AccessUnits(t *testing.T) {
	sps, pps := []byte{0x67, 0x42, 0xe0, 0x1f}, []byte{0x68, 0xce, 0x3c, 0x80}
	idr, slice := []byte{0x65, 0x88, 0x84}, []byte{0x41, 0x9a, 0x02}
	annexB := func(nalus ...[]byte) []byte {
		var b []byte
		for i, n := range nalus {
			if i%2 == 0 {
				b = append(b, 0, 0, 0, 1) // both start code lengths
			} else {
				b = append(b, 0, 0, 1)
			}
			b = append(b, n...)
		}
		return b
	}
	four := func(nalus ...[]byte) []byte {
		var b []byte
		for _, n := range nalus {
			b = append(append(b, 0, 0, 0, 1), n...)
		}
		return b
	}
	var p h264Params
	if _, key, ok := p.accessUnit(annexB(idr)); !key || ok {
		t.Fatal("a keyframe with no SPS/PPS known was sent")
	}
	au, key, ok := p.accessUnit(annexB(sps, pps, idr))
	if !key || !ok || !bytes.Equal(au, four(sps, pps, idr)) {
		t.Fatalf("keyframe % x", au)
	}
	au, key, ok = p.accessUnit(annexB(slice))
	if key || !ok || !bytes.Equal(au, four(slice)) {
		t.Fatalf("delta % x", au)
	}
	au, key, ok = p.accessUnit(annexB(idr))
	if !key || !ok || !bytes.Equal(au, four(sps, pps, idr)) {
		t.Fatalf("keyframe without its parameters: % x", au)
	}
	// An access unit delimiter or an SEI first: the keyframe still begins with its SPS and PPS (the delimiter, which
	// nothing may come before, is left out).
	aud, sei := []byte{0x09, 0xf0}, []byte{0x06, 0x05, 0x01}
	if au, _, _ := p.accessUnit(annexB(aud, sps, pps, idr)); !bytes.Equal(au, four(sps, pps, idr)) {
		t.Fatalf("keyframe after a delimiter: % x", au)
	}
	if au, _, _ := p.accessUnit(annexB(aud, sei, idr)); !bytes.Equal(au, four(sps, pps, sei, idr)) {
		t.Fatalf("keyframe with an SEI and no parameter sets: % x", au)
	}
	if au, key, _ := p.accessUnit(annexB(aud, slice)); key || !bytes.Equal(au, four(slice)) {
		t.Fatalf("delta after a delimiter: % x", au)
	}
	if _, _, ok := p.accessUnit(annexB(sps, pps)); ok {
		t.Fatal("parameter sets alone made an access unit")
	}
	newSPS := []byte{0x67, 0x64, 0x00, 0x28}
	au, _, _ = p.accessUnit(annexB(newSPS, idr))
	if !bytes.Equal(au, four(newSPS, pps, idr)) {
		t.Fatalf("keyframe with only its SPS: % x", au)
	}
}

// The video socket's queue: a run starts at a keyframe; past about avatarVideoQueue of waiting video it empties and
// starts again at the next keyframe, asking for one (restarted).
func TestAvatarVideoQueue(t *testing.T) {
	v := newAvatarVideoOut(nil)
	if v.offer(1, false, 0, []byte{1}) || len(v.q) != 0 {
		t.Fatal("a delta started a run")
	}
	v.offer(0, true, 0, []byte{2})
	v.offer(0, false, 40*time.Millisecond, []byte{3})
	if len(v.q) != 2 || v.q[0].frame[1] != avatarVideoKey {
		t.Fatalf("queue %d", len(v.q))
	}
	if !v.offer(0, false, avatarVideoQueue+time.Millisecond, []byte{4}) || len(v.q) != 0 || !v.needKey {
		t.Fatal("an overflow did not start a new run")
	}
	if v.offer(0, false, avatarVideoQueue+40*time.Millisecond, []byte{5}) || len(v.q) != 0 {
		t.Fatal("a delta went before the new run's keyframe")
	}
	v.offer(0, true, 2*avatarVideoQueue, []byte{6})
	if len(v.q) != 1 || v.q[0].frame[1] != avatarVideoKey {
		t.Fatal("the new run did not start at the keyframe")
	}
	if _, dropped := v.counts(); dropped != 5 {
		t.Fatalf("dropped %d, want 5", dropped)
	}
	v.restart()
	if v.offer(0, false, 3*avatarVideoQueue, []byte{7}) || len(v.q) != 0 {
		t.Fatal("a restarted run took a delta")
	}
}
