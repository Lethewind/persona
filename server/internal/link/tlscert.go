package link

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/linkwire"
)

const (
	hubKeyFileName      = "hub.key"
	hubCertFileName     = "hub.crt"
	hubNextKeyFileName  = "hub.next.key"
	hubNextCertFileName = "hub.next.crt"
	hubPrevKeyFileName  = "hub.prev.key"
	hubPrevCertFileName = "hub.prev.crt"
	hubRotationFileName = "rotation.json"
	maxHubTLSFileBytes  = 1 << 20
)

// Sentinel errors for hub SPKI TLS rotation validation.
var (
	ErrTLSSamePin      = errors.New("next TLS keypair has the same SPKI fingerprint as the active key")
	ErrTLSNoStagedNext = errors.New("no staged TLS rotation to commit")
	ErrTLSPinMismatch  = errors.New("staged TLS keypair does not match expected fp_next")
	ErrTLSInvalidInput = errors.New("invalid TLS certificate or key")
)

// RotationMetadata is persisted in tls/rotation.json (0600) while a rotation is staged.
// Alias over unexported struct keeps internal/link's app-exported-record count unchanged.
type RotationMetadata = rotationMetadata

type rotationMetadata struct {
	State         linkwire.TLSRotationState `json:"state"`
	FP            string                    `json:"fp,omitempty"`
	FPNext        string                    `json:"fp_next,omitempty"`
	PreparedAt    time.Time                 `json:"prepared_at,omitzero"`
	NextExpiresAt time.Time                 `json:"next_expires_at,omitzero"`
	Source        string                    `json:"source,omitempty"`
}

// RotationStatus describes the hub's current TLS identity and staged rotation slot.
type RotationStatus = rotationStatus

type rotationStatus struct {
	State         linkwire.TLSRotationState `json:"state"`
	Managed       bool                      `json:"managed"`
	FP            string                    `json:"fp,omitempty"`
	FPNext        string                    `json:"fp_next,omitempty"`
	PreparedAt    time.Time                 `json:"prepared_at,omitzero"`
	CertExpiresAt time.Time                 `json:"cert_expires_at,omitzero"`
	NextExpiresAt time.Time                 `json:"next_expires_at,omitzero"`
}

// LoadTLSFiles loads an external certificate/key pair and derives its SPKI pin.
func LoadTLSFiles(certFile, keyFile string) (tls.Certificate, string, error) {
	return pinnedHubCertificate(tls.LoadX509KeyPair(certFile, keyFile))
}

func pinnedHubCertificate(cert tls.Certificate, err error) (tls.Certificate, string, error) {
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if cert.Leaf == nil && len(cert.Certificate) > 0 {
		leaf, parseErr := x509.ParseCertificate(cert.Certificate[0])
		if parseErr != nil {
			return tls.Certificate{}, "", parseErr
		}
		cert.Leaf = leaf
	}
	if cert.Leaf == nil {
		return tls.Certificate{}, "", errors.New("TLS keypair has no leaf certificate")
	}
	return cert, Pin(cert.Leaf), nil
}

// LoadOrCreateHubTLS loads the managed hub TLS identity key in dir and renews its certificate when needed,
// never replacing an existing identity key.
func LoadOrCreateHubTLS(dir string, names []string, now time.Time) (tls.Certificate, string, error) {
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := ensureNoSymlinkPath(dir, hubKeyFileName); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := ensureNoSymlinkPath(dir, hubCertFileName); err != nil {
		return tls.Certificate{}, "", err
	}
	keyFile, certFile := filepath.Join(dir, hubKeyFileName), filepath.Join(dir, hubCertFileName)
	keyPEM, err := readRegularTLSFile(keyFile, false)
	if errors.Is(err, os.ErrNotExist) {
		if cErr := createHubTLSKey(keyFile); cErr != nil && !os.IsExist(cErr) {
			return tls.Certificate{}, "", cErr
		}
		keyPEM, err = readRegularTLSFile(keyFile, false) // a concurrent creator may have won the link
	}
	if err != nil {
		return tls.Certificate{}, "", err
	}
	defer clear(keyPEM)
	if err := os.Chmod(keyFile, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	signer, isP256, parseErr := parseHubPrivateKey(keyPEM)
	dns, ips := CertificateSANs(names)
	if certPEM, readErr := readRegularTLSFile(certFile, false); readErr == nil {
		if cert, pairErr := tls.X509KeyPair(certPEM, keyPEM); pairErr == nil {
			cert, fp, pinErr := pinnedHubCertificate(cert, nil)
			if pinErr == nil {
				leaf := cert.Leaf
				managedSelfSigned := isP256 &&
					len(cert.Certificate) == 1 &&
					leaf.Subject.CommonName == "Persona hub" &&
					bytes.Equal(leaf.RawIssuer, leaf.RawSubject)
				if !managedSelfSigned {
					// Never overwrite an imported external/CA-signed/chained certificate with a self-signed cert.
					if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
						return tls.Certificate{}, "", fmt.Errorf("%w: imported hub TLS certificate is outside validity window (%s..%s)",
							ErrTLSInvalidInput, leaf.NotBefore.UTC().Format(time.RFC3339), leaf.NotAfter.UTC().Format(time.RFC3339))
					}
					return cert, fp, nil
				}
				if !now.Before(leaf.NotBefore) && leaf.NotAfter.After(now.Add(30*24*time.Hour)) &&
					slices.Equal(leaf.DNSNames, dns) && slices.EqualFunc(leaf.IPAddresses, ips, net.IP.Equal) {
					return cert, fp, nil
				}
			}
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return tls.Certificate{}, "", readErr
	}
	if parseErr != nil {
		return tls.Certificate{}, "", parseErr
	}
	if !isP256 {
		return tls.Certificate{}, "", fmt.Errorf("TLS identity must be ECDSA P-256")
	}
	certPEM, err := signHubCertificate(signer, dns, ips, now)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := WritePrivate(certFile, certPEM, true); err != nil {
		return tls.Certificate{}, "", err
	}
	return pinnedHubCertificate(tls.X509KeyPair(certPEM, keyPEM))
}

// LoadHubTLSNext verifies any staged hub.next.{crt,key} pair (or external rotation.json metadata when !managed)
// in dir and returns its SPKI pin and metadata.
// Missing next files in managed mode return an idle state and clean up any stale rotation.json left behind by
// offline DR promotion; residual hub.next.* whose pin already became currentFP after a mid-commit crash are also cleaned up.
func LoadHubTLSNext(dir, currentFP string, managed bool) (string, RotationMetadata, error) {
	if dir == "" {
		return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
	}
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return "", RotationMetadata{}, err
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
	}
	certPath := filepath.Join(dir, hubNextCertFileName)
	keyPath := filepath.Join(dir, hubNextKeyFileName)
	_, cErr := os.Lstat(certPath)
	_, kErr := os.Lstat(keyPath)
	if !managed {
		if cErr != nil && !errors.Is(cErr, os.ErrNotExist) {
			return "", RotationMetadata{}, cErr
		}
		if kErr != nil && !errors.Is(kErr, os.ErrNotExist) {
			return "", RotationMetadata{}, kErr
		}
		if cErr == nil || kErr == nil {
			return "", RotationMetadata{}, errors.New("unexpected managed hub.next.* files present while external TLS is configured; run tls rotate --abort to clean up")
		}
		diskMeta, hasMeta, mErr := readRotationMetadata(dir)
		if mErr != nil {
			return "", RotationMetadata{}, mErr
		}
		if !hasMeta {
			return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
		}
		if diskMeta.Source != "external" {
			return "", RotationMetadata{}, fmt.Errorf("%w: unexpected non-external rotation.json (source=%q) while external TLS is configured", ErrTLSPinMismatch, diskMeta.Source)
		}
		if currentFP != "" && diskMeta.FPNext == currentFP {
			_ = removeRegularIfPresent(dir, hubRotationFileName)
			_ = syncDir(dir)
			return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
		}
		if diskMeta.FP != "" && currentFP != "" && diskMeta.FP != currentFP {
			return "", RotationMetadata{}, fmt.Errorf("%w: rotation.json active fp %s does not match current hub fp %s", ErrTLSPinMismatch, diskMeta.FP, currentFP)
		}
		if !ValidPin(diskMeta.FPNext) || diskMeta.FPNext == currentFP {
			return "", RotationMetadata{}, fmt.Errorf("%w: invalid external fp_next in rotation.json", ErrTLSPinMismatch)
		}
		diskMeta.State = linkwire.TLSRotationPrepared
		return diskMeta.FPNext, diskMeta, nil
	}
	if errors.Is(cErr, os.ErrNotExist) && errors.Is(kErr, os.ErrNotExist) {
		if _, _, mErr := readRotationMetadata(dir); mErr != nil {
			_ = removeRegularIfPresent(dir, hubRotationFileName)
			return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
		}
		// Clean up stale metadata if hub.next.* were already promoted offline (e.g. dr promote --promote-next-tls).
		_ = removeRegularIfPresent(dir, hubRotationFileName)
		return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
	}
	if errors.Is(cErr, os.ErrNotExist) || errors.Is(kErr, os.ErrNotExist) {
		return "", RotationMetadata{}, errors.New("incomplete staged TLS rotation: both hub.next.crt and hub.next.key are required")
	}
	if cErr != nil {
		return "", RotationMetadata{}, cErr
	}
	if kErr != nil {
		return "", RotationMetadata{}, kErr
	}
	cert, _, keyPEM, fpNext, err := verifyTLSPairFiles(certPath, keyPath)
	clear(keyPEM)
	if err != nil {
		return "", RotationMetadata{}, fmt.Errorf("verify staged next TLS keypair: %w", err)
	}
	diskMeta, hasMeta, mErr := readRotationMetadata(dir)
	if mErr != nil {
		return "", RotationMetadata{}, mErr
	}
	if currentFP != "" && fpNext == currentFP {
		// Crash recovery: atomic hub.{crt,key} promotion finished before residual hub.next.* / rotation.json cleanup.
		if hasMeta && diskMeta.FPNext == currentFP {
			_ = removeRegularIfPresent(dir, hubNextCertFileName)
			_ = removeRegularIfPresent(dir, hubNextKeyFileName)
			_ = removeRegularIfPresent(dir, hubRotationFileName)
			_ = syncDir(dir)
			return "", RotationMetadata{State: linkwire.TLSRotationIdle, FP: currentFP}, nil
		}
		return "", RotationMetadata{}, ErrTLSSamePin
	}
	if hasMeta {
		if diskMeta.FP != "" && currentFP != "" && diskMeta.FP != currentFP {
			return "", RotationMetadata{}, fmt.Errorf("%w: rotation.json active fp %s does not match current hub fp %s", ErrTLSPinMismatch, diskMeta.FP, currentFP)
		}
		if diskMeta.FPNext != "" && diskMeta.FPNext != fpNext {
			return "", RotationMetadata{}, fmt.Errorf("%w: rotation.json records %s, staged keypair is %s", ErrTLSPinMismatch, diskMeta.FPNext, fpNext)
		}
	}
	meta := RotationMetadata{
		State:         linkwire.TLSRotationPrepared,
		FP:            currentFP,
		FPNext:        fpNext,
		PreparedAt:    diskMeta.PreparedAt,
		NextExpiresAt: cert.Leaf.NotAfter.UTC(),
		Source:        diskMeta.Source,
	}
	return fpNext, meta, nil
}

// PrepareExternalHubTLSRotation validates an operator-supplied external certificate/key pair using the same
// LoadTLSFiles policy as external public.cert_file/key_file (allowing certbot symlinks and group-readable keys)
// and persists only rotation.json metadata without copying the external private key into dir.
func PrepareExternalHubTLSRotation(dir, currentFP, certFile, keyFile string, now time.Time) (RotationStatus, error) {
	if currentFP == "" {
		return RotationStatus{}, errors.New("hub TLS is not enabled")
	}
	if certFile == "" || keyFile == "" {
		return RotationStatus{}, fmt.Errorf("%w: cert_file and key_file must be provided together", ErrTLSInvalidInput)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return RotationStatus{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return RotationStatus{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return RotationStatus{}, err
	}
	cert, fpNext, err := LoadTLSFiles(certFile, keyFile)
	if err != nil {
		return RotationStatus{}, fmt.Errorf("%w: %v", ErrTLSInvalidInput, err)
	}
	if err := checkCertValidityWindow(cert.Leaf, now, "supplied next TLS certificate"); err != nil {
		return RotationStatus{}, err
	}
	if fpNext == "" {
		return RotationStatus{}, fmt.Errorf("%w: failed to derive SPKI pin for next TLS keypair", ErrTLSInvalidInput)
	}
	if fpNext == currentFP {
		return RotationStatus{}, ErrTLSSamePin
	}
	if err := ensureRegularOrAbsentTLSFile(dir, hubRotationFileName); err != nil {
		return RotationStatus{}, err
	}
	// External mode never keeps private keys inside hub.next.*; clean any leftover managed next files.
	if err := removeRegularIfPresent(dir, hubNextCertFileName); err != nil {
		return RotationStatus{}, fmt.Errorf("remove stale managed %s: %w", hubNextCertFileName, err)
	}
	if err := removeRegularIfPresent(dir, hubNextKeyFileName); err != nil {
		return RotationStatus{}, fmt.Errorf("remove stale managed %s: %w", hubNextKeyFileName, err)
	}
	preparedAt := now.UTC()
	meta := RotationMetadata{
		State:         linkwire.TLSRotationPrepared,
		FP:            currentFP,
		FPNext:        fpNext,
		PreparedAt:    preparedAt,
		NextExpiresAt: cert.Leaf.NotAfter.UTC(),
		Source:        "external",
	}
	if err := writeRotationMetadata(dir, meta); err != nil {
		return RotationStatus{}, err
	}
	return RotationStatus{
		State:         linkwire.TLSRotationPrepared,
		Managed:       false,
		FP:            currentFP,
		FPNext:        fpNext,
		PreparedAt:    preparedAt,
		NextExpiresAt: cert.Leaf.NotAfter.UTC(),
	}, nil
}

// ReadRotationMetadata reads and validates tls/rotation.json when present.
func ReadRotationMetadata(dir string) (RotationMetadata, bool, error) {
	return readRotationMetadata(dir)
}

func checkCertValidityWindow(leaf *x509.Certificate, now time.Time, label string) error {
	if leaf == nil {
		return fmt.Errorf("%w: %s has no leaf certificate", ErrTLSInvalidInput, label)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.Before(leaf.NotBefore) {
		return fmt.Errorf("%w: %s is not valid until %s", ErrTLSInvalidInput, label, leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	if !now.Before(leaf.NotAfter) {
		return fmt.Errorf("%w: %s expired at %s", ErrTLSInvalidInput, label, leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	return nil
}

// PrepareHubTLSRotation stages a new ECDSA P-256 keypair (or verifies supplied certFile/keyFile) into
// tls/hub.next.{key,crt} and tls/rotation.json (0600).
func PrepareHubTLSRotation(dir string, names []string, currentFP, certFile, keyFile string, now time.Time) (RotationStatus, error) {
	if currentFP == "" {
		return RotationStatus{}, errors.New("hub TLS is not enabled")
	}
	if (certFile != "") != (keyFile != "") {
		return RotationStatus{}, fmt.Errorf("%w: cert_file and key_file must be provided together", ErrTLSInvalidInput)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return RotationStatus{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return RotationStatus{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return RotationStatus{}, err
	}

	var certPEM, keyPEM []byte
	defer func() { clear(keyPEM) }()
	var leaf *x509.Certificate
	var fpNext, source string
	if certFile != "" {
		cert, cBytes, kBytes, pin, err := verifyTLSPairFiles(certFile, keyFile)
		if err != nil {
			clear(kBytes)
			return RotationStatus{}, fmt.Errorf("%w: verify next TLS keypair: %v", ErrTLSInvalidInput, err)
		}
		certPEM, keyPEM, leaf, fpNext, source = cBytes, kBytes, cert.Leaf, pin, "imported"
		if err := checkCertValidityWindow(leaf, now, "supplied next TLS certificate"); err != nil {
			return RotationStatus{}, err
		}
	} else {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return RotationStatus{}, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return RotationStatus{}, err
		}
		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		clear(der)
		dns, ips := CertificateSANs(names)
		certPEM, err = signHubCertificate(key, dns, ips, now)
		if err != nil {
			return RotationStatus{}, err
		}
		cert, pin, err := pinnedHubCertificate(tls.X509KeyPair(certPEM, keyPEM))
		if err != nil {
			return RotationStatus{}, err
		}
		leaf, fpNext, source = cert.Leaf, pin, "generated"
	}
	if fpNext == "" {
		return RotationStatus{}, fmt.Errorf("%w: failed to derive SPKI pin for next TLS keypair", ErrTLSInvalidInput)
	}
	if fpNext == currentFP {
		return RotationStatus{}, ErrTLSSamePin
	}
	if err := ensureRegularOrAbsentTLSFile(dir, hubRotationFileName); err != nil {
		return RotationStatus{}, err
	}
	if err := writeTLSPairAtomic(dir, hubNextCertFileName, hubNextKeyFileName, certPEM, keyPEM); err != nil {
		return RotationStatus{}, err
	}
	preparedAt := now.UTC()
	meta := RotationMetadata{
		State:         linkwire.TLSRotationPrepared,
		FP:            currentFP,
		FPNext:        fpNext,
		PreparedAt:    preparedAt,
		NextExpiresAt: leaf.NotAfter.UTC(),
		Source:        source,
	}
	if err := writeRotationMetadata(dir, meta); err != nil {
		_ = removeRegularIfPresent(dir, hubNextCertFileName)
		_ = removeRegularIfPresent(dir, hubNextKeyFileName)
		_ = syncDir(dir)
		return RotationStatus{}, err
	}
	return RotationStatus{
		State:         linkwire.TLSRotationPrepared,
		Managed:       true,
		FP:            currentFP,
		FPNext:        fpNext,
		PreparedAt:    preparedAt,
		NextExpiresAt: leaf.NotAfter.UTC(),
	}, nil
}

// CommitHubTLSRotation verifies staged hub.next.{crt,key} against stagedFPNext and now, backs up hub.{crt,key}
// to hub.prev.{crt,key}, and atomically promotes hub.next.* into hub.*.
func CommitHubTLSRotation(dir, currentFP, stagedFPNext string, now time.Time) (tls.Certificate, string, error) {
	if stagedFPNext == "" {
		return tls.Certificate{}, "", ErrTLSNoStagedNext
	}
	if stagedFPNext == currentFP {
		return tls.Certificate{}, "", ErrTLSSamePin
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return tls.Certificate{}, "", err
	}
	for _, name := range []string{hubCertFileName, hubKeyFileName, hubNextCertFileName, hubNextKeyFileName, hubPrevCertFileName, hubPrevKeyFileName, hubRotationFileName} {
		if err := ensureNoSymlinkPath(dir, name); err != nil {
			return tls.Certificate{}, "", err
		}
	}
	nextCert, nextCertPEM, nextKeyPEM, newFP, err := verifyTLSPairFiles(
		filepath.Join(dir, hubNextCertFileName),
		filepath.Join(dir, hubNextKeyFileName),
	)
	defer func() { clear(nextKeyPEM) }()
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("verify staged next TLS keypair: %w", err)
	}
	if err := checkCertValidityWindow(nextCert.Leaf, now, "staged next TLS certificate"); err != nil {
		return tls.Certificate{}, "", err
	}
	if newFP != stagedFPNext {
		return tls.Certificate{}, "", fmt.Errorf("%w: expected %s, got %s", ErrTLSPinMismatch, stagedFPNext, newFP)
	}
	if newFP == currentFP {
		return tls.Certificate{}, "", ErrTLSSamePin
	}
	if meta, ok, mErr := readRotationMetadata(dir); mErr != nil {
		return tls.Certificate{}, "", mErr
	} else if ok {
		if meta.FP != "" && currentFP != "" && meta.FP != currentFP {
			return tls.Certificate{}, "", fmt.Errorf("%w: rotation.json active fp %s does not match current hub fp %s", ErrTLSPinMismatch, meta.FP, currentFP)
		}
		if meta.FPNext != "" && meta.FPNext != newFP {
			return tls.Certificate{}, "", fmt.Errorf("%w: rotation.json records %s, staged keypair is %s", ErrTLSPinMismatch, meta.FPNext, newFP)
		}
	}

	curCertPath := filepath.Join(dir, hubCertFileName)
	curKeyPath := filepath.Join(dir, hubKeyFileName)
	curCertPEM, rcErr := readRegularTLSFile(curCertPath, false)
	if rcErr != nil && !errors.Is(rcErr, os.ErrNotExist) {
		return tls.Certificate{}, "", fmt.Errorf("read active TLS certificate for backup: %w", rcErr)
	}
	curKeyPEM, rkErr := readRegularTLSFile(curKeyPath, false)
	defer func() { clear(curKeyPEM) }()
	if rkErr != nil && !errors.Is(rkErr, os.ErrNotExist) {
		return tls.Certificate{}, "", fmt.Errorf("read active TLS key for backup: %w", rkErr)
	}
	if rcErr == nil && rkErr == nil {
		if bErr := writeTLSPairAtomic(dir, hubPrevCertFileName, hubPrevKeyFileName, curCertPEM, curKeyPEM); bErr != nil {
			return tls.Certificate{}, "", fmt.Errorf("backup previous TLS keypair: %w", bErr)
		}
	} else if (rcErr == nil) != (rkErr == nil) {
		return tls.Certificate{}, "", errors.New("incomplete active TLS keypair on disk before backup")
	}

	if err := writeTLSPairAtomic(dir, hubCertFileName, hubKeyFileName, nextCertPEM, nextKeyPEM); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("promote next TLS keypair: %w", err)
	}
	_ = removeRegularIfPresent(dir, hubNextCertFileName)
	_ = removeRegularIfPresent(dir, hubNextKeyFileName)
	_ = removeRegularIfPresent(dir, hubRotationFileName)
	_ = syncDir(dir)
	return nextCert, newFP, nil
}

// AbortHubTLSRotation removes staged hub.next.{crt,key} and rotation.json safely.
func AbortHubTLSRotation(dir string) error {
	if dir == "" {
		return nil
	}
	if err := ensureNoSymlinkPath(dir, ""); err != nil {
		return err
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var errs []error
	for _, name := range []string{hubNextCertFileName, hubNextKeyFileName, hubRotationFileName} {
		if err := removeRegularIfPresent(dir, name); err != nil {
			errs = append(errs, err)
		}
	}
	_ = syncDir(dir)
	return errors.Join(errs...)
}

// ReadHubTLSStatus summarizes the active TLS certificate and any staged next slot.
func ReadHubTLSStatus(dir, currentFP, stagedFPNext string, currentExpires time.Time, managed bool) RotationStatus {
	st := RotationStatus{
		State:         linkwire.TLSRotationIdle,
		Managed:       managed,
		FP:            currentFP,
		FPNext:        stagedFPNext,
		CertExpiresAt: currentExpires.UTC(),
	}
	if stagedFPNext != "" {
		st.State = linkwire.TLSRotationPrepared
	}
	if dir != "" {
		if meta, ok, err := readRotationMetadata(dir); err == nil && ok && st.State == linkwire.TLSRotationPrepared {
			st.PreparedAt = meta.PreparedAt.UTC()
			if !meta.NextExpiresAt.IsZero() {
				st.NextExpiresAt = meta.NextExpiresAt.UTC()
			}
		}
		if st.State == linkwire.TLSRotationPrepared && managed {
			if certPEM, err := readRegularTLSFile(filepath.Join(dir, hubNextCertFileName), false); err == nil {
				if block, _ := pem.Decode(certPEM); block != nil {
					if leaf, err := x509.ParseCertificate(block.Bytes); err == nil {
						st.NextExpiresAt = leaf.NotAfter.UTC()
					}
				}
			}
		}
	}
	return st
}

// CertificateSANs splits and canonicalizes names into sorted unique DNS and IP SANs.
func CertificateSANs(names []string) ([]string, []net.IP) {
	dns := []string{}
	ips := []net.IP{}
	names = slices.Clone(names)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if ip := net.ParseIP(name); ip != nil {
			ips = append(ips, ip)
		} else if name != "" {
			dns = append(dns, name)
		}
	}
	return dns, ips
}

func createHubTLSKey(path string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	defer clear(der)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	defer clear(keyPEM)
	return WritePrivate(path, keyPEM, false)
}

func parseHubPrivateKey(keyPEM []byte) (crypto.Signer, bool, error) {
	var block *pem.Block
	rest := keyPEM
	for {
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, false, fmt.Errorf("invalid TLS identity PEM")
		}
		if strings.Contains(block.Type, "PRIVATE KEY") {
			break
		}
	}
	if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if key, ok := parsed.(*ecdsa.PrivateKey); ok && key.Curve == elliptic.P256() {
			return key, true, nil
		}
		if signer, ok := parsed.(crypto.Signer); ok {
			return signer, false, nil
		}
		return nil, false, fmt.Errorf("TLS identity must be ECDSA P-256")
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, key.Curve == elliptic.P256(), nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, false, nil
	}
	return nil, false, fmt.Errorf("invalid TLS identity private key")
}

func signHubCertificate(signer crypto.Signer, dns []string, ips []net.IP, now time.Time) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Persona hub"},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: dns, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, signer.Public(), signer)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

func verifyTLSPairFiles(certPath, keyPath string) (tls.Certificate, []byte, []byte, string, error) {
	certPEM, err := readRegularTLSFile(certPath, false)
	if err != nil {
		return tls.Certificate{}, nil, nil, "", err
	}
	keyPEM, err := readRegularTLSFile(keyPath, true)
	if err != nil {
		return tls.Certificate{}, nil, nil, "", err
	}
	cert, pin, err := pinnedHubCertificate(tls.X509KeyPair(certPEM, keyPEM))
	if err != nil {
		clear(keyPEM)
		return tls.Certificate{}, nil, nil, "", err
	}
	return cert, certPEM, keyPEM, pin, nil
}

func readRegularTLSFile(filePath string, require0600 bool) ([]byte, error) {
	li, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular file %s", filePath)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(li, fi) || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("file %s changed or is not a regular file", filePath)
	}
	if require0600 && runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("private file %s has overly permissive mode %04o (require 0600)", filePath, fi.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHubTLSFileBytes+1))
	if err != nil {
		clear(data)
		return nil, err
	}
	if int64(len(data)) > maxHubTLSFileBytes {
		clear(data)
		return nil, fmt.Errorf("file %s exceeds max size of %d bytes", filePath, maxHubTLSFileBytes)
	}
	return data, nil
}

func ensureNoSymlinkPath(root, rel string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(rootAbs); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("refusing symlink or non-directory TLS path %s", rootAbs)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if rel == "" || rel == "." {
		return nil
	}
	cur := rootAbs
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink TLS path %s", cur)
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return fmt.Errorf("refusing non-directory TLS parent path %s", cur)
		}
	}
	return nil
}

func ensureRegularOrAbsentTLSFile(dir, name string) error {
	if err := ensureNoSymlinkPath(dir, name); err != nil {
		return err
	}
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular TLS path %s", p)
	}
	return nil
}

func stageTempFile0600(dir, pattern string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

func writeTLSPairAtomic(dir, certName, keyName string, certPEM, keyPEM []byte) error {
	if err := ensureNoSymlinkPath(dir, keyName); err != nil {
		return err
	}
	if err := ensureNoSymlinkPath(dir, certName); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	keyDst := filepath.Join(dir, keyName)
	crtDst := filepath.Join(dir, certName)

	var priorKey []byte
	hadPriorKey := false
	if _, err := os.Lstat(keyDst); err == nil {
		b, rErr := readRegularTLSFile(keyDst, false)
		if rErr != nil {
			return fmt.Errorf("read existing TLS key %s before replace: %w", keyDst, rErr)
		}
		priorKey = b
		hadPriorKey = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	defer func() { clear(priorKey) }()

	keyTmp, err := stageTempFile0600(dir, ".hub-tls-key-*", keyPEM)
	if err != nil {
		return err
	}
	defer os.Remove(keyTmp)
	crtTmp, err := stageTempFile0600(dir, ".hub-tls-crt-*", certPEM)
	if err != nil {
		return err
	}
	defer os.Remove(crtTmp)

	if err := os.Rename(keyTmp, keyDst); err != nil {
		return err
	}
	if err := os.Rename(crtTmp, crtDst); err != nil {
		if hadPriorKey {
			_ = WritePrivate(keyDst, priorKey, true)
		} else {
			_ = os.Remove(keyDst)
		}
		return err
	}
	return syncDir(dir)
}

func readRotationMetadata(dir string) (RotationMetadata, bool, error) {
	if err := ensureNoSymlinkPath(dir, hubRotationFileName); err != nil {
		return RotationMetadata{}, false, err
	}
	data, err := readRegularTLSFile(filepath.Join(dir, hubRotationFileName), true)
	if errors.Is(err, os.ErrNotExist) {
		return RotationMetadata{}, false, nil
	}
	if err != nil {
		return RotationMetadata{}, false, err
	}
	var meta RotationMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return RotationMetadata{}, false, fmt.Errorf("parse %s: %w", hubRotationFileName, err)
	}
	return meta, true, nil
}

func writeRotationMetadata(dir string, meta RotationMetadata) error {
	if err := ensureNoSymlinkPath(dir, hubRotationFileName); err != nil {
		return err
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := WritePrivate(filepath.Join(dir, hubRotationFileName), append(b, '\n'), true); err != nil {
		return err
	}
	return syncDir(dir)
}

func removeRegularIfPresent(dir, name string) error {
	if err := ensureNoSymlinkPath(dir, name); err != nil {
		return err
	}
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to remove non-regular TLS file %s", p)
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	_ = f.Close()
	return err
}
