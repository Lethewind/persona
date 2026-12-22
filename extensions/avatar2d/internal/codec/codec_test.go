package codec

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

func TestLayout(t *testing.T) {
	var p params
	if unsafe.Sizeof(p) != 924 || unsafe.Offsetof(p.Complexity) != 832 || unsafe.Offsetof(p.Skip) != 860 || unsafe.Offsetof(p.Threads) != 892 || unsafe.Offsetof(p.Denoise) != 908 || unsafe.Sizeof(picture{}) != 80 || unsafe.Sizeof(info{}) != 7192 || unsafe.Sizeof(layer{}) != 56 {
		t.Fatal("LP64 ABI does not match OpenH264 2.7.0")
	}
	for _, osName := range []string{"darwin", "linux"} {
		for _, arch := range []string{"amd64", "arm64"} {
			s := platforms[osName+"/"+arch]
			for _, h := range []string{s.archive, s.digest} {
				b, err := hex.DecodeString(h)
				if err != nil || len(b) != 32 {
					t.Fatalf("missing SHA-256 for %s/%s", osName, arch)
				}
			}
		}
	}
}
func TestFailClosed(t *testing.T) {
	d := t.TempDir()
	local := filepath.Join(d, "wrong")
	if err := os.WriteFile(local, []byte("not an executable"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{local, ""} {
		if path == "" {
			name := "libopenh264-" + Version + "-" + platforms[runtime.GOOS+"/"+runtime.GOARCH].suffix
			if err := os.Rename(local, filepath.Join(d, "openh264", name)); err != nil {
				t.Fatal(err)
			}
		}
		l, err := Load(t.Context(), d, path, true)
		if l != nil || err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatal("unverified file accepted or replaced", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l, err := Load(ctx, t.TempDir(), "", true)
	if err == nil || l != nil || !strings.Contains(err.Error(), "cannot download") {
		t.Fatal(err)
	}
}

// An opt-in smoke test, not a network or library prerequisite for unit tests.
func TestCiscoLibrary(t *testing.T) {
	local := os.Getenv("AVATAR2D_TEST_OPENH264")
	if local == "" {
		t.Skip("provide the Cisco library path to exercise the native ABI")
	}
	l, err := Load(t.Context(), t.TempDir(), local, true)
	if err != nil {
		t.Fatal(err)
	}
	e, err := l.New(448, 768, 25)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	yuv := bytes.Repeat([]byte{128}, 448*768*3/2)
	for i := range 55 {
		if i == 2 {
			if err = e.ForceKeyFrame(); err != nil {
				t.Fatal(err)
			}
		}
		b, err := e.Encode(yuv)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(b, []byte{0, 0, 0, 1}) {
			t.Fatal("expected Annex B")
		}
		if i == 0 || i == 2 {
			if b[4]&31 != 7 || b[5] != 66 || b[6]&0x40 == 0 || !bytes.Contains(b, []byte{0, 0, 0, 1, 0x65}) {
				t.Fatalf("missing constrained baseline SPS/IDR: %x", b[:min(12, len(b))])
			}
		}
	}
}
