package pushcrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	pub, err := PublicKey(base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte(`{"aps":{"alert":{"title":"Claude 在问你","body":"要继续吗"}}}`)
	sealed, err := Seal(pub, msg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("Claude")) || len(sealed) != 65+len(msg)+16 {
		t.Fatalf("sealed = %d bytes, want enc + ciphertext + tag", len(sealed))
	}
	got, err := Open(priv, sealed)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("open = %q, %v", got, err)
	}
}

func TestOpenRejectsOtherKeyAndTampering(t *testing.T) {
	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	other, _ := ecdh.P256().GenerateKey(rand.Reader)
	sealed, err := Seal(priv.PublicKey(), []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(other, sealed); err == nil {
		t.Fatal("opened with another key")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := Open(priv, sealed); err == nil {
		t.Fatal("opened a tampered payload")
	}
}

func TestPublicKeyRejectsGarbage(t *testing.T) {
	for _, s := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := PublicKey(s); err == nil {
			t.Errorf("PublicKey(%q) accepted", s)
		}
	}
}

// vector is shared with apple/PersonaTests/PushCryptoTests.swift: CryptoKit must open what Go sealed.
var vector = struct{ priv, sealed, plain string }{
	"el2PlP5fa1q1OuNd1M8/leos7rSG4OzZEtfcyKlg6+c=",
	"BPiOTTGm5iJ8tQtSQqbHrovSzSW2yT+HV5ZEVWNfR5MxHcfJwmgfSpX9ObAWjgpGZDtRFUECe+QM3aLYLNx8tpxnkHQpRVbQB7BPH5sM3hC3TnI2ytruFlACROnZ5eckOeENMvMR95KJh7/d65/VCaK+zcafUX8sfqLHz8JCMfHOhPpFiBHMNej4OmTTkZ1ri6s81YWRb6PJ0D2gqe8PYnI9BE5vliK+hABGKhOQs+mUmXVhK2MbZerzwkFRCzYMJQEHd/NzaBHB78QCDQMy/hCRITH6EQyH8N2DX/79GZ1GKzqYC3f6oJYFZIZw/sKbbkmGlUnqOrN9gRCSERHyW+Lbc1fpeBqoDVV6F86z8xcTWygZ79I4ssqh2poGguuxeZWaMF6+hyE+xK3Ou9CVXLcGXiYSxCh9",
	`{"aps":{"alert":{"title":"Claude 在问你","subtitle":"重构 · 笔记本","body":"要继续吗？"},"category":"INTERACTION_QUESTION","thread-id":"s1"},"interaction_id":"ix1","machine_id":"m1","session_id":"s1","iat":1798000000}`,
}

func TestSharedVectorOpens(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString(vector.priv)
	priv, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := base64.StdEncoding.DecodeString(vector.sealed)
	got, err := Open(priv, sealed)
	if err != nil || string(got) != vector.plain {
		t.Fatalf("open = %q, %v", got, err)
	}
}

func TestSealAndOpenNilKeys(t *testing.T) {
	if _, err := Seal(nil, []byte("secret")); err == nil || !strings.Contains(err.Error(), "push key: missing") {
		t.Fatalf("Seal(nil, ...) = err %v, want push key: missing", err)
	}

	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(priv.PublicKey(), []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		sealed []byte
	}{
		{name: "nil payload", sealed: nil},
		{name: "empty payload", sealed: []byte{}},
		{name: "short payload", sealed: make([]byte, MinSealed-1)},
		{name: "valid sealed payload", sealed: sealed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Open(nil, tc.sealed)
			if err == nil || !strings.Contains(err.Error(), "push key: missing") {
				t.Fatalf("Open(nil, %s) = (%v, %v), want error containing %q", tc.name, got, err, "push key: missing")
			}
			if got != nil {
				t.Fatalf("Open(nil, %s) returned non-nil plaintext: %v", tc.name, got)
			}
		})
	}
}

func TestOpenRejectsShortSealedPayloads(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	validEmpty, err := Seal(priv.PublicKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(validEmpty) != MinSealed {
		t.Fatalf("len(validEmpty) = %d, want MinSealed (%d)", len(validEmpty), MinSealed)
	}

	for _, tc := range []struct {
		name   string
		sealed []byte
	}{
		{name: "nil", sealed: nil},
		{name: "empty", sealed: []byte{}},
		{name: "1B", sealed: []byte{0x04}},
		{name: "64B", sealed: bytes.Repeat([]byte{0x04}, 64)},
		{name: "EncLen(65B)", sealed: append([]byte(nil), validEmpty[:EncLen]...)},
		{name: "80B(MinSealed-1)", sealed: append([]byte(nil), validEmpty[:MinSealed-1]...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Open(priv, tc.sealed)
			if err == nil || !strings.Contains(err.Error(), "push payload: too short") {
				t.Fatalf("Open(priv, %s) = (%v, %v), want error containing %q", tc.name, got, err, "push payload: too short")
			}
			if got != nil {
				t.Fatalf("Open(priv, %s) returned non-nil plaintext: %v", tc.name, got)
			}
		})
	}
}

func TestOpenCutoverInfoCompatibility(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := hpke.NewDHKEMPublicKey(priv.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte(`{"aps":{"content-available":1},"cutover":true}`)
	sealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(cutoverInfo), msg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(priv, sealed)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("Open(cutoverInfo) = (%q, %v), want %q", got, err, msg)
	}
}

func TestSealOpenConcurrent(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey()
	pk, err := hpke.NewDHKEMPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	cutoverMsg := []byte("concurrent-cutover")
	cutoverSealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(cutoverInfo), cutoverMsg)
	if err != nil {
		t.Fatal(err)
	}

	const workers = 16
	const iters = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				msg := []byte(fmt.Sprintf(`{"worker":%d,"iter":%d}`, id, i))
				sealed, err := Seal(pub, msg)
				if err != nil {
					errs <- fmt.Errorf("Seal: %w", err)
					return
				}
				got, err := Open(priv, sealed)
				if err != nil || !bytes.Equal(got, msg) {
					errs <- fmt.Errorf("Open: got=%q err=%v", got, err)
					return
				}
				gotCutover, err := Open(priv, cutoverSealed)
				if err != nil || !bytes.Equal(gotCutover, cutoverMsg) {
					errs <- fmt.Errorf("Open(cutover): got=%q err=%v", gotCutover, err)
					return
				}
				if _, err := Open(nil, sealed); err == nil {
					errs <- fmt.Errorf("Open(nil, sealed) unexpectedly succeeded")
					return
				}
				if _, err := Open(priv, sealed[:MinSealed-1]); err == nil {
					errs <- fmt.Errorf("Open(priv, short) unexpectedly succeeded")
					return
				}
				if _, err := Seal(nil, msg); err == nil {
					errs <- fmt.Errorf("Seal(nil, msg) unexpectedly succeeded")
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
