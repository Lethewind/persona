package link

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestHubTLSRotationLifecycleAndGuards(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	now := time.Now().UTC().Truncate(time.Second)
	names := []string{"hub-1.persona.invalid"}

	cert1, fp1, err := LoadOrCreateHubTLS(dir, names, now)
	requireNoError(t, err)
	requireThat(t, ValidPin(fp1), "invalid initial fp %q", fp1)

	// Idle status reports no staged fp_next.
	st := ReadHubTLSStatus(dir, fp1, "", cert1.Leaf.NotAfter.UTC(), true)
	requireEqual(t, st.State, linkwire.TLSRotationIdle)
	requireEqual(t, st.FP, fp1)
	requireEqual(t, st.FPNext, "")

	// Commit before prepare fails with ErrTLSNoStagedNext.
	_, _, err = CommitHubTLSRotation(dir, fp1, "", now)
	requireThat(t, errors.Is(err, ErrTLSNoStagedNext), "commit without staged: %v", err)

	// Prepare generates a distinct P-256 key pair into hub.next.{crt,key} + rotation.json (0600).
	prep, err := PrepareHubTLSRotation(dir, names, fp1, "", "", now.Add(time.Minute))
	requireNoError(t, err)
	requireEqual(t, prep.State, linkwire.TLSRotationPrepared)
	requireThat(t, ValidPin(prep.FPNext) && prep.FPNext != fp1, "fp_next %q vs fp1 %q", prep.FPNext, fp1)
	requireEqual(t, prep.PreparedAt, now.Add(time.Minute))
	for _, f := range []string{"hub.next.crt", "hub.next.key", "rotation.json"} {
		info, statErr := os.Stat(filepath.Join(dir, f))
		requireNoError(t, statErr)
		requireEqual(t, info.Mode().Perm(), os.FileMode(0o600))
	}

	// LoadHubTLSNext restores staged fp_next across hub restarts.
	loadedNext, meta, err := LoadHubTLSNext(dir, fp1, true)
	requireNoError(t, err)
	requireEqual(t, loadedNext, prep.FPNext)
	requireEqual(t, meta.FPNext, prep.FPNext)

	// Commit rejects a mismatched expected pin.
	_, _, err = CommitHubTLSRotation(dir, fp1, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", now.Add(2*time.Minute))
	requireThat(t, errors.Is(err, ErrTLSPinMismatch), "mismatched expected pin: %v", err)

	// Commit atomically promotes hub.next.* -> hub.*, backs up hub.prev.*, and clears staged files.
	cert2, fp2, err := CommitHubTLSRotation(dir, fp1, prep.FPNext, now.Add(2*time.Minute))
	requireNoError(t, err)
	requireEqual(t, fp2, prep.FPNext)
	requireThat(t, MatchPin(cert2.Leaf, fp2) && !MatchPin(cert2.Leaf, fp1), "committed cert pin mismatch")
	for _, gone := range []string{"hub.next.crt", "hub.next.key", "rotation.json"} {
		_, statErr := os.Stat(filepath.Join(dir, gone))
		requireThat(t, os.IsNotExist(statErr), "%s still exists after commit", gone)
	}
	prevCert, prevFP, err := LoadTLSFiles(filepath.Join(dir, "hub.prev.crt"), filepath.Join(dir, "hub.prev.key"))
	requireNoError(t, err)
	requireEqual(t, prevFP, fp1)
	requireThat(t, MatchPin(prevCert.Leaf, fp1), "hub.prev backup mismatch")

	// Reloading active hub TLS yields the committed key.
	reloaded, reloadedFP, err := LoadOrCreateHubTLS(dir, names, now.Add(3*time.Minute))
	requireNoError(t, err)
	requireEqual(t, reloadedFP, fp2)
	requireThat(t, MatchPin(reloaded.Leaf, fp2), "reloaded active cert mismatch")

	// Prepare -> Abort cleanly removes hub.next.* and rotation.json.
	prep2, err := PrepareHubTLSRotation(dir, names, fp2, "", "", now.Add(4*time.Minute))
	requireNoError(t, err)
	requireThat(t, prep2.FPNext != fp2, "second prepare reused key")
	requireNoError(t, AbortHubTLSRotation(dir))
	for _, gone := range []string{"hub.next.crt", "hub.next.key", "rotation.json"} {
		_, statErr := os.Stat(filepath.Join(dir, gone))
		requireThat(t, os.IsNotExist(statErr), "%s still exists after abort", gone)
	}
	nextAfterAbort, _, err := LoadHubTLSNext(dir, fp2, true)
	requireNoError(t, err)
	requireEqual(t, nextAfterAbort, "")
}

func TestHubTLSRotationImportValidationAndDRCleanup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	extDir := filepath.Join(t.TempDir(), "ext")
	now := time.Now().UTC().Truncate(time.Second)

	_, fp1, err := LoadOrCreateHubTLS(dir, []string{"hub-1.persona.invalid"}, now)
	requireNoError(t, err)
	_, fpExt, err := LoadOrCreateHubTLS(extDir, []string{"hub-1.persona.invalid"}, now)
	requireNoError(t, err)

	// Reject fp_next == fp.
	_, err = PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(dir, "hub.crt"), filepath.Join(dir, "hub.key"), now)
	requireThat(t, errors.Is(err, ErrTLSSamePin), "same pin should fail: %v", err)

	// Reject world/group-readable private key (must be 0600 in managed import).
	badKey := filepath.Join(t.TempDir(), "world.key")
	rawKey, err := os.ReadFile(filepath.Join(extDir, "hub.key"))
	requireNoError(t, err)
	requireNoError(t, os.WriteFile(badKey, rawKey, 0o644))
	_, err = PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(extDir, "hub.crt"), badKey, now)
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "0644 private key should return ErrTLSInvalidInput, got %v", err)

	// Reject symlink private key in managed import.
	symKey := filepath.Join(t.TempDir(), "sym.key")
	requireNoError(t, os.Symlink(filepath.Join(extDir, "hub.key"), symKey))
	_, err = PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(extDir, "hub.crt"), symKey, now)
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "symlink private key should return ErrTLSInvalidInput, got %v", err)

	// Valid external pair imports cleanly.
	st, err := PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(extDir, "hub.crt"), filepath.Join(extDir, "hub.key"), now)
	requireNoError(t, err)
	requireEqual(t, st.FPNext, fpExt)

	// Simulate offline DR promote (`--promote-next-tls`): hub.next.{crt,key} moved onto hub.{crt,key}
	// while rotation.json stayed behind. LoadHubTLSNext should clear stale rotation.json and return "".
	requireNoError(t, os.Remove(filepath.Join(dir, "hub.next.crt")))
	requireNoError(t, os.Remove(filepath.Join(dir, "hub.next.key")))
	fpAfterDR, _, err := LoadHubTLSNext(dir, fpExt, true)
	requireNoError(t, err)
	requireEqual(t, fpAfterDR, "")
	_, statErr := os.Stat(filepath.Join(dir, "rotation.json"))
	requireThat(t, os.IsNotExist(statErr), "stale rotation.json was not cleaned up")
}

func TestLoadOrCreateHubTLSPreservesImportedCertAndParsesECParams(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// 1. CA-signed certificate (even with CN="Persona hub" and expiring in 10 days) must NEVER be overwritten with self-signed.
	dir := filepath.Join(t.TempDir(), "tls-ca")
	requireNoError(t, os.MkdirAll(dir, 0o700))
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireNoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Corp CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	requireNoError(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	requireNoError(t, err)

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireNoError(t, err)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Persona hub"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(10 * 24 * time.Hour), // <30d triggers managed renewal if misclassified
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"hub.example.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	requireNoError(t, err)
	chainPEM := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...,
	)
	ecDER, err := x509.MarshalECPrivateKey(leafKey)
	requireNoError(t, err)
	// Prepend EC PARAMETERS block like `openssl ecparam -genkey` produces.
	keyWithParams := append(
		pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: []byte{0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07}}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})...,
	)
	requireNoError(t, os.WriteFile(filepath.Join(dir, "hub.crt"), chainPEM, 0o600))
	requireNoError(t, os.WriteFile(filepath.Join(dir, "hub.key"), keyWithParams, 0o600))

	gotCert, gotFP, err := LoadOrCreateHubTLS(dir, []string{"different-san.persona.invalid"}, now)
	requireNoError(t, err)
	requireEqual(t, len(gotCert.Certificate), 2)
	requireThat(t, ValidPin(gotFP), "expected valid pin")
	// Verify file on disk was NOT overwritten with a self-signed cert.
	onDisk, err := os.ReadFile(filepath.Join(dir, "hub.crt"))
	requireNoError(t, err)
	requireEqual(t, string(onDisk), string(chainPEM))

	// Expired imported CA cert must return an error instead of silently overwriting with self-signed.
	_, _, err = LoadOrCreateHubTLS(dir, []string{"hub.example.com"}, now.Add(20*24*time.Hour))
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "expired imported cert should error, got %v", err)
	onDiskAfter, err := os.ReadFile(filepath.Join(dir, "hub.crt"))
	requireNoError(t, err)
	requireEqual(t, string(onDiskAfter), string(chainPEM))

	// 2. Non-P256 private key without a valid cert must be rejected (fixed dead branch).
	rsaDir := filepath.Join(t.TempDir(), "tls-rsa")
	requireNoError(t, os.MkdirAll(rsaDir, 0o700))
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	requireNoError(t, err)
	rsaPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})
	requireNoError(t, os.WriteFile(filepath.Join(rsaDir, "hub.key"), rsaPEM, 0o600))
	_, _, err = LoadOrCreateHubTLS(rsaDir, []string{"hub.persona.invalid"}, now)
	requireThat(t, err != nil, "non-P256 key without cert must fail")
}

func TestHubTLSRotationValidityWindowCrashRecoveryAndExternalMode(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dir := filepath.Join(t.TempDir(), "tls")
	_, fp1, err := LoadOrCreateHubTLS(dir, []string{"hub-1.persona.invalid"}, now)
	requireNoError(t, err)

	// 1. Not-yet-valid and expired certs rejected on Prepare and Commit.
	futureDir := filepath.Join(t.TempDir(), "future")
	_, _, err = LoadOrCreateHubTLS(futureDir, []string{"hub-1.persona.invalid"}, now.Add(48*time.Hour))
	requireNoError(t, err)
	_, err = PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(futureDir, "hub.crt"), filepath.Join(futureDir, "hub.key"), now)
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "not-yet-valid prepare: %v", err)

	pastDir := filepath.Join(t.TempDir(), "past")
	_, _, err = LoadOrCreateHubTLS(pastDir, []string{"hub-1.persona.invalid"}, now.Add(-400*24*time.Hour))
	requireNoError(t, err)
	_, err = PrepareHubTLSRotation(dir, nil, fp1, filepath.Join(pastDir, "hub.crt"), filepath.Join(pastDir, "hub.key"), now)
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "expired prepare: %v", err)

	// Stage a valid cert, then commit at a time after its NotAfter -> rejected.
	prep, err := PrepareHubTLSRotation(dir, []string{"hub-1.persona.invalid"}, fp1, "", "", now)
	requireNoError(t, err)
	_, _, err = CommitHubTLSRotation(dir, fp1, prep.FPNext, prep.NextExpiresAt.Add(time.Minute))
	requireThat(t, errors.Is(err, ErrTLSInvalidInput), "expired commit: %v", err)

	// 2. rotation.json with mismatched active meta.FP rejected by LoadHubTLSNext and CommitHubTLSRotation.
	badMeta, _ := json.Marshal(RotationMetadata{
		State: linkwire.TLSRotationPrepared, FP: "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", FPNext: prep.FPNext, PreparedAt: now,
	})
	requireNoError(t, os.WriteFile(filepath.Join(dir, "rotation.json"), badMeta, 0o600))
	_, _, err = LoadHubTLSNext(dir, fp1, true)
	requireThat(t, errors.Is(err, ErrTLSPinMismatch), "mismatched meta.FP LoadHubTLSNext: %v", err)
	_, _, err = CommitHubTLSRotation(dir, fp1, prep.FPNext, now)
	requireThat(t, errors.Is(err, ErrTLSPinMismatch), "mismatched meta.FP CommitHubTLSRotation: %v", err)

	// 3. Crash recovery: hub.next.* pin == currentFP AND rotation.json FPNext == currentFP -> clean up residual files.
	crashMeta, _ := json.Marshal(RotationMetadata{
		State: linkwire.TLSRotationPrepared, FP: fp1, FPNext: prep.FPNext, PreparedAt: now,
	})
	requireNoError(t, os.WriteFile(filepath.Join(dir, "rotation.json"), crashMeta, 0o600))
	restored, _, err := LoadHubTLSNext(dir, prep.FPNext, true)
	requireNoError(t, err)
	requireEqual(t, restored, "")
	for _, gone := range []string{"hub.next.crt", "hub.next.key", "rotation.json"} {
		_, statErr := os.Stat(filepath.Join(dir, gone))
		requireThat(t, os.IsNotExist(statErr), "crash recovery did not remove %s", gone)
	}

	// 4. External TLS mode: allows symlink + 0640 key, writes ONLY rotation.json (never hub.next.key), restores across restart.
	extLive := filepath.Join(t.TempDir(), "ext-live")
	extTarget := filepath.Join(t.TempDir(), "ext-target")
	_, fpExtNext, err := LoadOrCreateHubTLS(extTarget, []string{"hub.example.com"}, now)
	requireNoError(t, err)
	requireNoError(t, os.Chmod(filepath.Join(extTarget, "hub.key"), 0o640))
	requireNoError(t, os.MkdirAll(extLive, 0o700))
	symCert := filepath.Join(extLive, "fullchain.pem")
	symKey := filepath.Join(extLive, "privkey.pem")
	requireNoError(t, os.Symlink(filepath.Join(extTarget, "hub.crt"), symCert))
	requireNoError(t, os.Symlink(filepath.Join(extTarget, "hub.key"), symKey))

	extTLSDir := filepath.Join(t.TempDir(), "hub-tls-ext")
	extSt, err := PrepareExternalHubTLSRotation(extTLSDir, fp1, symCert, symKey, now)
	requireNoError(t, err)
	requireEqual(t, extSt.FPNext, fpExtNext)
	_, nextKeyErr := os.Stat(filepath.Join(extTLSDir, "hub.next.key"))
	requireThat(t, os.IsNotExist(nextKeyErr), "external mode must not copy private key to hub.next.key")
	reloadedExt, _, err := LoadHubTLSNext(extTLSDir, fp1, false)
	requireNoError(t, err)
	requireEqual(t, reloadedExt, fpExtNext)
	// After external files swapped offline, restart cleans up rotation.json.
	afterSwap, _, err := LoadHubTLSNext(extTLSDir, fpExtNext, false)
	requireNoError(t, err)
	requireEqual(t, afterSwap, "")
	_, metaErr := os.Stat(filepath.Join(extTLSDir, "rotation.json"))
	requireThat(t, os.IsNotExist(metaErr), "external offline swap did not clear rotation.json")

	// 5. writeTLSPairAtomic refuses to overwrite or delete an unreadable existing keyDst.
	guardDir := filepath.Join(t.TempDir(), "guard")
	requireNoError(t, os.MkdirAll(guardDir, 0o700))
	unreadableKey := filepath.Join(guardDir, "hub.key")
	requireNoError(t, os.WriteFile(unreadableKey, []byte("original-key"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(unreadableKey, 0o600) })
	err = writeTLSPairAtomic(guardDir, "hub.crt", "hub.key", []byte("new-crt"), []byte("new-key"))
	requireThat(t, err != nil, "writeTLSPairAtomic should fail when existing keyDst is unreadable")
	requireNoError(t, os.Chmod(unreadableKey, 0o600))
	stillThere, err := os.ReadFile(unreadableKey)
	requireNoError(t, err)
	requireEqual(t, string(stillThere), "original-key")
}

func TestPinnedTLSConfigDualKeyHandshake(t *testing.T) {
	dir1 := filepath.Join(t.TempDir(), "tls1")
	dir2 := filepath.Join(t.TempDir(), "tls2")
	dir3 := filepath.Join(t.TempDir(), "tls3")
	now := time.Now().UTC()

	c1, fp1, err := LoadOrCreateHubTLS(dir1, []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	c2, fp2, err := LoadOrCreateHubTLS(dir2, []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	c3, fp3, err := LoadOrCreateHubTLS(dir3, []string{"127.0.0.1"}, now)
	requireNoError(t, err)

	requireThat(t, MatchPin(c1.Leaf, fp1, fp2), "c1 should match {fp1, fp2}")
	requireThat(t, MatchPin(c2.Leaf, fp1, fp2), "c2 should match {fp1, fp2}")
	requireThat(t, !MatchPin(c3.Leaf, fp1, fp2), "c3 should not match {fp1, fp2}")
	requireThat(t, PinsIntersect(fp1, fp2, fp2, fp3), "sets sharing fp2 must intersect")
	requireThat(t, !PinsIntersect(fp1, "", fp3, ""), "disjoint sets must not intersect")

	// Unidirectional PinContinues: attacker submitting {fp: fp3, fp_next: fp1} MUST fail against (fp1, fp2).
	requireThat(t, PinContinues(fp1, fp2, fp1), "active pin continues")
	requireThat(t, PinContinues(fp1, fp2, fp2), "staged pin continues")
	requireThat(t, !PinContinues(fp1, fp2, fp3), "unknown pin must not continue")
	requireThat(t, PinContinues("", "", ""), "plaintext continues plaintext")
	requireThat(t, !PinContinues("", "", fp1), "plaintext must not continue pinned")

	// Verify PinnedTLSConfig verifies leaf cert against either fp1 or fp2.
	cfg := PinnedTLSConfig(fp1, fp2)
	requireNoError(t, cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c1.Leaf}}))
	requireNoError(t, cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c2.Leaf}}))
	err = cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c3.Leaf}})
	requireThat(t, errors.Is(err, errPin), "wrong key error: %v", err)

	// Verify livePinnedTLSConfig observes pin promotion dynamically.
	var pins livePins
	pins.set(fp1, fp2)
	liveCfg := livePinnedTLSConfig(pins.get)
	requireNoError(t, liveCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c1.Leaf}}))
	requireNoError(t, liveCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c2.Leaf}}))
	pins.set(fp2, "")
	err = liveCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c1.Leaf}})
	requireThat(t, errors.Is(err, errPin), "retired key should be rejected after promotion: %v", err)
	requireNoError(t, liveCfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{c2.Leaf}}))
}

func TestPinnedLiveClientRotation(t *testing.T) {
	now := time.Now().UTC()
	c1, fp1, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls1"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	c2, fp2, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls2"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	_, fp3, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls3"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)
	_, fpEvil, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls4"), []string{"127.0.0.1"}, now)
	requireNoError(t, err)

	var active atomic.Pointer[tls.Certificate]
	active.Store(&c1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return active.Load(), nil
		},
	})
	httpSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = httpSrv.Serve(tlsLn) }()
	t.Cleanup(func() { _ = httpSrv.Close() })
	baseURL := "https://" + ln.Addr().String()

	client, apply := PinnedLive(fp1, "")
	resp, err := client.Get(baseURL)
	requireNoError(t, err)
	resp.Body.Close()

	// Unknown active pin is rejected (anti-MITM).
	gotFP, gotNext, changed := apply(fpEvil, fp1)
	requireThat(t, !changed && gotFP == fp1 && gotNext == "", "unknown pin must be rejected: (%q, %q, %v)", gotFP, gotNext, changed)

	getKeepAlive := func(url string) (reused bool, err error) {
		req, rErr := http.NewRequest(http.MethodGet, url, nil)
		if rErr != nil {
			return false, rErr
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		}))
		resp, gErr := client.Do(req)
		if gErr != nil {
			return false, gErr
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return reused, nil
	}

	// Stage fp2 -> server swaps to c2 -> establish and confirm keep-alive connection on c2.
	gotFP, gotNext, changed = apply(fp1, fp2)
	requireThat(t, changed && gotFP == fp1 && gotNext == fp2, "prepare apply = (%q, %q, %v)", gotFP, gotNext, changed)
	active.Store(&c2)
	client.CloseIdleConnections()
	_, err = getKeepAlive(baseURL)
	requireNoError(t, err)
	reused, err := getKeepAlive(baseURL)
	requireNoError(t, err)
	requireThat(t, reused, "expected keep-alive connection reuse on c2 before abort")

	// Abort fp2 -> apply MUST evict idle keep-alive connections without manual CloseIdleConnections()!
	gotFP, gotNext, changed = apply(fp1, "")
	requireThat(t, changed && gotFP == fp1 && gotNext == "", "abort apply = (%q, %q, %v)", gotFP, gotNext, changed)
	if _, err := getKeepAlive(baseURL); err == nil {
		t.Fatal("expected aborted cert c2 keep-alive connection to be evicted immediately")
	}

	// Re-stage fp2, establish keep-alive on c2, then replace fp2 -> fp3: idle conn on c2 MUST be evicted!
	_, _, changed = apply(fp1, fp2)
	requireThat(t, changed, "re-stage fp2")
	_, err = getKeepAlive(baseURL)
	requireNoError(t, err)
	reused, err = getKeepAlive(baseURL)
	requireNoError(t, err)
	requireThat(t, reused, "expected keep-alive connection reuse on c2 before re-stage")
	_, _, changed = apply(fp1, fp3)
	requireThat(t, changed, "replace fp2 with fp3")
	if _, err := getKeepAlive(baseURL); err == nil {
		t.Fatal("expected replaced cert c2 keep-alive connection to be evicted immediately")
	}

	// Stage fp2 again, commit fp2 -> old c1 is retired and idle conn on c1 is evicted.
	_, _, _ = apply(fp1, fp2)
	gotFP, gotNext, changed = apply(fp2, "")
	requireThat(t, changed && gotFP == fp2 && gotNext == "", "commit apply = (%q, %q, %v)", gotFP, gotNext, changed)
	active.Store(&c1)
	client.CloseIdleConnections()
	if resp, err := client.Get(baseURL); err == nil {
		resp.Body.Close()
		t.Fatal("expected retired cert c1 to fail after promotion")
	}
}

func TestLoadHubTLSNextExternalModeRejectsOrphanManagedFilesAndSymlinkPrepareGuard(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// Finding 3 [P2]: In !managed (external TLS) mode, orphan hub.next.{crt,key} with no rotation.json
	// MUST return a diagnostic error and NEVER advertise the orphan managed key as fp_next.
	extDir := filepath.Join(t.TempDir(), "tls-ext-orphan")
	_, fpManaged, err := LoadOrCreateHubTLS(extDir, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	prep, err := PrepareHubTLSRotation(extDir, []string{"hub.persona.invalid"}, fpManaged, "", "", now)
	requireNoError(t, err)
	requireNoError(t, os.Remove(filepath.Join(extDir, "rotation.json")))

	_, fpExternal, err := LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "ext-active"), []string{"hub.example.com"}, now)
	requireNoError(t, err)

	gotFPNext, _, err := LoadHubTLSNext(extDir, fpExternal, false)
	requireThat(t, err != nil, "expected error for orphan hub.next.{crt,key} in external mode")
	requireEqual(t, gotFPNext, "")

	// Orphan hub.next.crt alone in !managed mode also returns error.
	requireNoError(t, os.Remove(filepath.Join(extDir, "hub.next.key")))
	gotFPNext, _, err = LoadHubTLSNext(extDir, fpExternal, false)
	requireThat(t, err != nil, "expected error for orphan hub.next.crt in external mode")
	requireEqual(t, gotFPNext, "")

	// AbortHubTLSRotation cleans up the orphan file so external mode returns clean idle.
	requireNoError(t, AbortHubTLSRotation(extDir))
	gotFPNext, st, err := LoadHubTLSNext(extDir, fpExternal, false)
	requireNoError(t, err)
	requireEqual(t, gotFPNext, "")
	requireEqual(t, st.State, linkwire.TLSRotationIdle)

	// Non-external rotation.json without hub.next.* in !managed mode returns a clear mismatch error.
	nonExtMeta, _ := json.Marshal(RotationMetadata{
		State: linkwire.TLSRotationPrepared, FP: fpExternal, FPNext: prep.FPNext, PreparedAt: now, Source: "generated",
	})
	requireNoError(t, os.WriteFile(filepath.Join(extDir, "rotation.json"), nonExtMeta, 0o600))
	gotFPNext, _, err = LoadHubTLSNext(extDir, fpExternal, false)
	requireThat(t, errors.Is(err, ErrTLSPinMismatch), "expected mismatch error for non-external rotation.json in external mode, got %v", err)
	requireEqual(t, gotFPNext, "")

	// Nit #2: PrepareHubTLSRotation checks rotation.json symlink BEFORE overwriting existing valid hub.next.{crt,key}.
	symDir := filepath.Join(t.TempDir(), "tls-sym-meta")
	_, fpBase, err := LoadOrCreateHubTLS(symDir, []string{"hub.persona.invalid"}, now)
	requireNoError(t, err)
	_, err = PrepareHubTLSRotation(symDir, []string{"hub.persona.invalid"}, fpBase, "", "", now)
	requireNoError(t, err)
	origNextCert, err := os.ReadFile(filepath.Join(symDir, "hub.next.crt"))
	requireNoError(t, err)
	origNextKey, err := os.ReadFile(filepath.Join(symDir, "hub.next.key"))
	requireNoError(t, err)

	decoy := filepath.Join(t.TempDir(), "decoy.json")
	requireNoError(t, os.WriteFile(decoy, []byte("{}"), 0o600))
	requireNoError(t, os.Remove(filepath.Join(symDir, "rotation.json")))
	requireNoError(t, os.Symlink(decoy, filepath.Join(symDir, "rotation.json")))

	_, err = PrepareHubTLSRotation(symDir, []string{"hub.persona.invalid"}, fpBase, "", "", now.Add(time.Minute))
	requireThat(t, err != nil, "expected symlink rotation.json to fail PrepareHubTLSRotation")
	afterNextCert, err := os.ReadFile(filepath.Join(symDir, "hub.next.crt"))
	requireNoError(t, err)
	afterNextKey, err := os.ReadFile(filepath.Join(symDir, "hub.next.key"))
	requireNoError(t, err)
	requireEqual(t, string(afterNextCert), string(origNextCert))
	requireEqual(t, string(afterNextKey), string(origNextKey))

	// Nit #4: PrepareHubTLSRotation also rejects a directory at rotation.json BEFORE touching hub.next.*.
	requireNoError(t, os.Remove(filepath.Join(symDir, "rotation.json")))
	requireNoError(t, os.Mkdir(filepath.Join(symDir, "rotation.json"), 0o700))
	_, err = PrepareHubTLSRotation(symDir, []string{"hub.persona.invalid"}, fpBase, "", "", now.Add(2*time.Minute))
	requireThat(t, err != nil, "expected directory rotation.json to fail PrepareHubTLSRotation")
	afterNextCert, err = os.ReadFile(filepath.Join(symDir, "hub.next.crt"))
	requireNoError(t, err)
	afterNextKey, err = os.ReadFile(filepath.Join(symDir, "hub.next.key"))
	requireNoError(t, err)
	requireEqual(t, string(afterNextCert), string(origNextCert))
	requireEqual(t, string(afterNextKey), string(origNextKey))

	// P2 #1: PrepareExternalHubTLSRotation fails cleanly and does NOT write rotation.json if hub.next.{crt,key} is a symlink.
	extNextSrc := filepath.Join(t.TempDir(), "ext-next-src")
	_, _, err = LoadOrCreateHubTLS(extNextSrc, []string{"hub.example.com"}, now)
	requireNoError(t, err)
	for _, symName := range []string{hubNextCertFileName, hubNextKeyFileName} {
		badExtDir := filepath.Join(t.TempDir(), "ext-sym-"+symName)
		requireNoError(t, os.MkdirAll(badExtDir, 0o700))
		requireNoError(t, os.Symlink(decoy, filepath.Join(badExtDir, symName)))
		_, err := PrepareExternalHubTLSRotation(badExtDir, fpExternal, filepath.Join(extNextSrc, "hub.crt"), filepath.Join(extNextSrc, "hub.key"), now)
		requireThat(t, err != nil, "expected PrepareExternalHubTLSRotation to fail when %s is a symlink", symName)
		_, metaStatErr := os.Lstat(filepath.Join(badExtDir, hubRotationFileName))
		requireThat(t, errors.Is(metaStatErr, os.ErrNotExist), "rotation.json must not be written when %s removal fails", symName)
	}
}
