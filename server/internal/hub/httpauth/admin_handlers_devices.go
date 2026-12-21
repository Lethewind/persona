package httpauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Devices page handlers and the owner-sharing projection (exact root logic).

func DeviceIneligibleReason(role, kind string) string { return deviceIneligibleReason(role, kind) }

func deviceIneligibleReason(role, kind string) string {
	switch {
	case kind == "link" || role == "link":
		return "link_credential"
	case role == "answer":
		return "answer_only_credential"
	case kind == "peer":
		return "peer_credential"
	case kind == "extension":
		return "extension_credential"
	case kind == "pair":
		return "pair_credential"
	case kind == "master" || kind == "manager":
		return "master_credential"
	default:
		return "restricted_credential"
	}
}

// DeviceSharingOwner is the exported projection used by the root alias wrapper.
func DeviceSharingOwner(tok db.DeviceToken, issuer string, binding *db.OwnerBinding) *DeviceOwner {
	return deviceSharingOwner(tok, issuer, binding)
}

func deviceSharingOwner(tok db.DeviceToken, issuer string, binding *db.OwnerBinding) *DeviceOwner {
	if binding != nil {
		if binding.Issuer != "" && binding.Issuer != issuer {
			return &DeviceOwner{
				Revoked:          tok.RevokedAt != nil || binding.Revoked,
				IneligibleReason: "other_authority",
			}
		}
		revoked := tok.RevokedAt != nil || binding.Revoked
		if revoked {
			return &DeviceOwner{
				Subject:          binding.Subject,
				Revision:         binding.Revision,
				Revoked:          true,
				IneligibleReason: "revoked",
			}
		}
		if binding.Subject != nil {
			return &DeviceOwner{
				Subject:  binding.Subject,
				Revision: binding.Revision,
			}
		}
	}
	if tok.RevokedAt != nil {
		return &DeviceOwner{
			Revoked:          true,
			IneligibleReason: "revoked",
		}
	}
	if !db.OrdinaryOwnerCredential(tok.Role, tok.Kind) {
		return &DeviceOwner{
			IneligibleReason: deviceIneligibleReason(tok.Role, tok.Kind),
		}
	}
	return &DeviceOwner{Enrollable: true}
}

// HandleDevices is GET /api/v1/admin/devices.
func (a *Admin) HandleDevices(w http.ResponseWriter, r *http.Request) {
	if a.MemberRefuses(w) {
		return
	}
	store, ok := a.d.DeviceStore()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	list, err := store.DeviceTokens(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var byID map[string]db.OwnerBinding
	var autoByID map[string]db.OwnerAutoEnrollment
	nameByID := make(map[string]string, len(list))
	for _, tok := range list {
		nameByID[tok.ID] = tok.Name
	}
	issuer := a.d.HubID()
	if bs, ok := a.d.OwnerBindings(); ok && bs != nil && issuer != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		rows, err := bs.OwnerBindings(ctx, issuer)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		byID = make(map[string]db.OwnerBinding, len(rows))
		for _, b := range rows {
			byID[b.CredentialID] = b
		}
		if as, ok := a.d.OwnerAuto(); ok && as != nil {
			if autoRows, err := as.OwnerAutoEnrollments(ctx, issuer); err == nil {
				autoByID = make(map[string]db.OwnerAutoEnrollment, len(autoRows))
				for _, e := range autoRows {
					autoByID[e.CredentialID] = e
				}
			}
		}
	}
	devices := make([]Device, 0, len(list))
	for _, tok := range list {
		item := Device{DeviceToken: tok}
		if byID != nil {
			var binding *db.OwnerBinding
			if b, ok := byID[tok.ID]; ok {
				binding = &b
			}
			item.SharingOwner = deviceSharingOwner(tok, issuer, binding)
			if item.SharingOwner != nil && item.SharingOwner.Subject != nil {
				if auto, ok := autoByID[tok.ID]; ok {
					item.SharingOwner.AutoEnrolled = true
					if auto.ApprovingCredentialID != "" {
						item.SharingOwner.ApprovedByDeviceName = nameByID[auto.ApprovingCredentialID]
					}
				}
			}
		}
		devices = append(devices, item)
	}
	writeJSON(w, DevicesResponse{Devices: devices})
}

// HandleDeleteDevice is DELETE /api/v1/admin/devices/{id}.
func (a *Admin) HandleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	if a.MemberRefuses(w) {
		return
	}
	store, ok := a.d.DeviceStore()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	id := r.PathValue("id")
	ok, err := store.RevokeDeviceToken(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such device"))
		return
	}
	a.d.Machines.Revoked(id)
	a.d.Machines.SendRevocations(a.d.Machines.NewlyReachable(nil, a.d.Machines.MeshView()))
	a.logf("admin: device token %s revoked", id)
	writeJSON(w, map[string]any{"ok": true})
}

// HandlePairDevice is POST /api/v1/admin/devices/pair.
func (a *Admin) HandlePairDevice(w http.ResponseWriter, r *http.Request) {
	if a.MemberRefuses(w) {
		return
	}
	p, err := a.d.Machines.NewPairCode(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	rows, size, err := QRRows(p.PairURL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.logf("admin: pairing code for a phone")
	writeJSON(w, map[string]any{"pair_url": p.PairURL, "url": p.URL, "expires_at": p.ExpiresAt, "fp": p.FP,
		"qr": map[string]any{"size": size, "rows": rows}})
}

// QRRows is text's QR code (level L), one string of 0/1 per row without the quiet zone.
func QRRows(text string) ([]string, int, error) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, 0, err
	}
	rows := make([]string, code.Size)
	var b strings.Builder
	for y := range code.Size {
		b.Reset()
		for x := range code.Size {
			if code.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return rows, code.Size, nil
}

// MemberRefuses answers 409 member_hub for what the center manages for the whole group (devices).
func (a *Admin) MemberRefuses(w http.ResponseWriter) bool {
	if !a.d.Machines.IsMember() {
		return false
	}
	c := a.d.Machines.CenterID()
	name := a.d.Machines.HubNameOf(c)
	if name == "" {
		name = a.d.Machines.ShortID(c)
	}
	writeErrCode(w, http.StatusConflict, "member_hub", i18n.Err("hub-admin_devices.member_hub", i18n.Args{"name": name}))
	return true
}
