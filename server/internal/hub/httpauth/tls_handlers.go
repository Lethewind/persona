package httpauth

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/linkwire"
)

// TLSHandlerDeps configures the loopback CLI TLS rotation handlers.
// Exported alias over unexported struct keeps the application layer free of app-exported-record.
type TLSHandlerDeps = tlsHandlerDeps

type tlsHandlerDeps struct {
	RotateMu    *sync.Mutex
	Dir         string
	CertFile    string
	KeyFile     string
	Names       func() []string
	Now         func() time.Time
	Snapshot    func() (port int, cert *tls.Certificate, fp, fpNext, rotationDiag string)
	SetFPNext   func(fpNext string)
	ApplyCommit func(cert *tls.Certificate, newFP string)
	OnChanged   func()
	Logf        func(string, ...any)
}

// TLSStatusResponse is returned by GET /api/v1/admin/cli/tls/status.
type TLSStatusResponse = tlsStatusResponse

type tlsStatusResponse struct {
	Enabled            bool                      `json:"enabled"`
	Managed            bool                      `json:"managed"`
	State              linkwire.TLSRotationState `json:"state"`
	Port               int                       `json:"port,omitempty"`
	FP                 string                    `json:"fp,omitempty"`
	FPNext             string                    `json:"fp_next,omitempty"`
	PreparedAt         time.Time                 `json:"prepared_at,omitzero"`
	CertExpiresAt      time.Time                 `json:"cert_expires_at,omitzero"`
	NextExpiresAt      time.Time                 `json:"next_expires_at,omitzero"`
	RotationDiagnostic string                    `json:"rotation_error,omitempty"`
}

// TLSRotateRequest is accepted by POST /api/v1/admin/cli/tls/rotate.
type TLSRotateRequest = tlsRotateRequest

type tlsRotateRequest struct {
	Action   linkwire.TLSRotationAction `json:"action"`
	CertFile string                     `json:"cert_file,omitempty"`
	KeyFile  string                     `json:"key_file,omitempty"`
}

// TLSRotateResponse is returned by POST /api/v1/admin/cli/tls/rotate.
type TLSRotateResponse = tlsRotateResponse

type tlsRotateResponse struct {
	Action        linkwire.TLSRotationAction `json:"action"`
	State         linkwire.TLSRotationState  `json:"state"`
	FP            string                     `json:"fp,omitempty"`
	FPNext        string                     `json:"fp_next,omitempty"`
	PreviousFP    string                     `json:"previous_fp,omitempty"`
	PreparedAt    time.Time                  `json:"prepared_at,omitzero"`
	CertExpiresAt time.Time                  `json:"cert_expires_at,omitzero"`
	NextExpiresAt time.Time                  `json:"next_expires_at,omitzero"`
}

func tlsDirOf(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "tls")
}

func tlsCertExpiry(cert *tls.Certificate) time.Time {
	if cert == nil || cert.Leaf == nil {
		return time.Time{}
	}
	return cert.Leaf.NotAfter.UTC()
}

func tlsNow(d TLSHandlerDeps) time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

func decodeStrictTLSJSONBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

// ServeTLSStatus serves GET /api/v1/admin/cli/tls/status.
func ServeTLSStatus(w http.ResponseWriter, _ *http.Request, d TLSHandlerDeps) {
	if d.RotateMu != nil {
		d.RotateMu.Lock()
	}
	port, cert, fp, fpNext, diag := d.Snapshot()
	managed := d.CertFile == "" && d.KeyFile == ""
	enabled := port > 0 && fp != ""
	var resp tlsStatusResponse
	if !enabled {
		resp = tlsStatusResponse{
			Enabled:            false,
			Managed:            managed,
			State:              linkwire.TLSRotationIdle,
			RotationDiagnostic: diag,
		}
	} else {
		tlsDir := tlsDirOf(d.Dir)
		if diag == "" && fpNext == "" && tlsDir != "" {
			if _, _, err := link.LoadHubTLSNext(tlsDir, fp, managed); err != nil {
				diag = err.Error()
			}
		}
		st := link.ReadHubTLSStatus(tlsDir, fp, fpNext, tlsCertExpiry(cert), managed)
		resp = tlsStatusResponse{
			Enabled:            true,
			Managed:            managed,
			State:              st.State,
			Port:               port,
			FP:                 st.FP,
			FPNext:             st.FPNext,
			PreparedAt:         st.PreparedAt,
			CertExpiresAt:      st.CertExpiresAt,
			NextExpiresAt:      st.NextExpiresAt,
			RotationDiagnostic: diag,
		}
	}
	if d.RotateMu != nil {
		d.RotateMu.Unlock()
	}
	writeJSON(w, resp)
}

// ServeTLSRotate serves POST /api/v1/admin/cli/tls/rotate.
func ServeTLSRotate(w http.ResponseWriter, r *http.Request, d TLSHandlerDeps) {
	var req tlsRotateRequest
	if err := decodeStrictTLSJSONBody(w, r, &req, 64<<10); err != nil {
		writeDRBodyError(w, err)
		return
	}
	if !req.Action.Valid() {
		writeErrCode(w, http.StatusBadRequest, "invalid_action", errors.New("action must be prepare, commit, or abort"))
		return
	}
	req.CertFile = strings.TrimSpace(req.CertFile)
	req.KeyFile = strings.TrimSpace(req.KeyFile)
	if req.Action != linkwire.TLSRotationPrepare && (req.CertFile != "" || req.KeyFile != "") {
		writeErrCode(w, http.StatusBadRequest, "unexpected_flags", errors.New("cert_file and key_file are only valid with prepare"))
		return
	}
	if (req.CertFile != "") != (req.KeyFile != "") {
		writeErrCode(w, http.StatusBadRequest, "invalid_tls_files", errors.New("cert_file and key_file must be provided together"))
		return
	}

	var resp tlsRotateResponse
	notifyChanged := false
	lock := func() {
		if d.RotateMu != nil {
			d.RotateMu.Lock()
		}
	}
	unlock := func() {
		if d.RotateMu != nil {
			d.RotateMu.Unlock()
		}
	}

	lock()
	port, curCert, curFP, stagedFPNext, _ := d.Snapshot()
	if port <= 0 || curFP == "" {
		unlock()
		writeErrCode(w, http.StatusConflict, "tls_disabled", errors.New("hub TLS is not enabled"))
		return
	}
	managed := d.CertFile == "" && d.KeyFile == ""
	tlsDir := tlsDirOf(d.Dir)
	if tlsDir == "" {
		unlock()
		writeErrCode(w, http.StatusConflict, "no_data_dir", errors.New("hub data directory is required for TLS rotation"))
		return
	}
	now := tlsNow(d)

	switch req.Action {
	case linkwire.TLSRotationPrepare:
		var st link.RotationStatus
		var err error
		if !managed {
			if req.CertFile == "" {
				unlock()
				writeErrCode(w, http.StatusConflict, "external_tls_requires_files",
					errors.New("public.cert_file and public.key_file are configured; pass --cert and --key"))
				return
			}
			st, err = link.PrepareExternalHubTLSRotation(tlsDir, curFP, req.CertFile, req.KeyFile, now)
		} else {
			var names []string
			if d.Names != nil {
				names = d.Names()
			}
			st, err = link.PrepareHubTLSRotation(tlsDir, names, curFP, req.CertFile, req.KeyFile, now)
		}
		if err != nil {
			unlock()
			writeTLSRotateError(w, err)
			return
		}
		d.SetFPNext(st.FPNext)
		if d.Logf != nil {
			d.Logf("hub TLS rotation prepared: fp=%s fp_next=%s", curFP, st.FPNext)
		}
		notifyChanged = true
		resp = tlsRotateResponse{
			Action:        req.Action,
			State:         st.State,
			FP:            curFP,
			FPNext:        st.FPNext,
			PreparedAt:    st.PreparedAt,
			CertExpiresAt: tlsCertExpiry(curCert),
			NextExpiresAt: st.NextExpiresAt,
		}
	case linkwire.TLSRotationCommit:
		if stagedFPNext == "" {
			unlock()
			writeErrCode(w, http.StatusConflict, "no_staged_rotation", link.ErrTLSNoStagedNext)
			return
		}
		var newCert tls.Certificate
		var newFP string
		var err error
		if managed {
			newCert, newFP, err = link.CommitHubTLSRotation(tlsDir, curFP, stagedFPNext, now)
		} else {
			newCert, newFP, err = commitExternalTLSRotation(tlsDir, d.CertFile, d.KeyFile, curFP, stagedFPNext, now)
		}
		if err != nil {
			unlock()
			writeTLSRotateError(w, err)
			return
		}
		d.ApplyCommit(&newCert, newFP)
		if d.Logf != nil {
			d.Logf("hub TLS rotation committed: previous_fp=%s fp=%s", curFP, newFP)
		}
		notifyChanged = true
		resp = tlsRotateResponse{
			Action:        req.Action,
			State:         linkwire.TLSRotationIdle,
			FP:            newFP,
			PreviousFP:    curFP,
			CertExpiresAt: tlsCertExpiry(&newCert),
		}
	case linkwire.TLSRotationAbort:
		if err := link.AbortHubTLSRotation(tlsDir); err != nil {
			unlock()
			writeErrCode(w, http.StatusInternalServerError, "tls_abort_failed", err)
			return
		}
		d.SetFPNext("")
		if d.Logf != nil {
			d.Logf("hub TLS rotation aborted: fp=%s", curFP)
		}
		notifyChanged = stagedFPNext != ""
		resp = tlsRotateResponse{
			Action:        req.Action,
			State:         linkwire.TLSRotationIdle,
			FP:            curFP,
			CertExpiresAt: tlsCertExpiry(curCert),
		}
	}
	unlock()
	if notifyChanged && d.OnChanged != nil {
		d.OnChanged()
	}
	writeJSON(w, resp)
}

func commitExternalTLSRotation(tlsDir, certFile, keyFile, currentFP, stagedFPNext string, now time.Time) (tls.Certificate, string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cert, fp, err := link.LoadTLSFiles(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("%w: load external TLS files for commit: %v", link.ErrTLSInvalidInput, err)
	}
	if cert.Leaf == nil || now.Before(cert.Leaf.NotBefore) || !now.Before(cert.Leaf.NotAfter) {
		return tls.Certificate{}, "", fmt.Errorf("%w: external TLS certificate is outside its validity window", link.ErrTLSInvalidInput)
	}
	if fp == currentFP {
		return tls.Certificate{}, "", link.ErrTLSSamePin
	}
	if fp != stagedFPNext {
		return tls.Certificate{}, "", fmt.Errorf("%w: external files have %s, expected %s", link.ErrTLSPinMismatch, fp, stagedFPNext)
	}
	if meta, ok, mErr := link.ReadRotationMetadata(tlsDir); mErr != nil {
		return tls.Certificate{}, "", mErr
	} else if ok {
		if meta.FP != "" && currentFP != "" && meta.FP != currentFP {
			return tls.Certificate{}, "", fmt.Errorf("%w: rotation.json active fp %s does not match current hub fp %s", link.ErrTLSPinMismatch, meta.FP, currentFP)
		}
		if meta.FPNext != "" && meta.FPNext != fp {
			return tls.Certificate{}, "", fmt.Errorf("%w: rotation.json records %s, external keypair is %s", link.ErrTLSPinMismatch, meta.FPNext, fp)
		}
	}
	if err := link.AbortHubTLSRotation(tlsDir); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("clear staged rotation metadata: %w", err)
	}
	return cert, fp, nil
}

func writeTLSRotateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, link.ErrTLSSamePin):
		writeErrCode(w, http.StatusConflict, "same_pin", err)
	case errors.Is(err, link.ErrTLSNoStagedNext):
		writeErrCode(w, http.StatusConflict, "no_staged_rotation", err)
	case errors.Is(err, link.ErrTLSPinMismatch):
		writeErrCode(w, http.StatusConflict, "pin_mismatch", err)
	case errors.Is(err, link.ErrTLSInvalidInput):
		writeErrCode(w, http.StatusBadRequest, "invalid_tls_files", err)
	default:
		writeErrCode(w, http.StatusInternalServerError, "tls_rotate_failed", err)
	}
}
