package publicshare

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Sharing) adminOverviewManagers(ctx context.Context, issuer string, labelBySub map[string]string) []adminOwnerManager {
	type entry struct {
		id   string
		name string
	}
	entries := map[string]entry{}
	if idents, err := h.host.BusIdentities(ctx); err == nil {
		for _, bi := range idents {
			if bi.Role != "manager" {
				continue
			}
			name := bi.Name
			if name == "" {
				name = bi.ID
			}
			entries[bi.ID] = entry{id: bi.ID, name: name}
		}
	}
	for _, id := range h.host.SharingCapableManagers() {
		if _, ok := entries[id]; !ok {
			entries[id] = entry{id: id, name: id}
		}
	}

	bindingByMgr := map[string]db.ManagerOwnerBinding{}
	if ms := h.host.ManagerOwner(); ms != nil {
		if list, err := ms.ManagerOwnerBindings(ctx, issuer); err == nil {
			for _, b := range list {
				bindingByMgr[b.ManagerID] = b
				if _, ok := entries[b.ManagerID]; !ok {
					entries[b.ManagerID] = entry{id: b.ManagerID, name: b.ManagerID}
				}
			}
		}
	}

	out := make([]adminOwnerManager, 0, len(entries))
	for id, e := range entries {
		online, capable := h.host.ManagerPresence(id)
		row := adminOwnerManager{
			ID:             id,
			Name:           e.name,
			Online:         online,
			SharingCapable: capable,
		}
		if b, ok := bindingByMgr[id]; ok {
			sub := b.Subject
			boundAt := b.BoundAt
			row.OwnerSubject = &sub
			row.OwnerLabel = labelBySub[sub]
			row.BindingRevision = b.Revision
			row.BoundAt = &boundAt
			row.AutoBound = b.BoundBy == db.ManagerBindingActorAuto
		}
		out = append(out, row)
	}
	owner := h.host.DevicesOwner()
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == owner && out[j].ID != owner {
			return true
		}
		if out[j].ID == owner && out[i].ID != owner {
			return false
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (h *Sharing) isRegisteredManager(ctx context.Context, managerID string) bool {
	if managerID == "" {
		return false
	}
	// A successful roster read is authoritative, including an empty list.
	// Any error — notably ErrNoBusStore when no store exists — falls back to
	// live presence, matching the pre-move hub behavior.
	if idents, err := h.host.BusIdentities(ctx); err == nil {
		for _, bi := range idents {
			if bi.ID == managerID && bi.Role == "manager" {
				return true
			}
		}
		return false
	}
	online, _ := h.host.ManagerPresence(managerID)
	return online
}

type adminManagerOwnerStatus struct {
	ManagerID       string  `json:"manager_id"`
	OwnerSubject    *string `json:"owner_subject"`
	BindingRevision int64   `json:"binding_revision"`
}

type adminShareRevokeResponse struct {
	ShareID             string `json:"share_id"`
	Revision            int64  `json:"revision"`
	Status              string `json:"status"`
	TargetKind          string `json:"target_kind"`
	OwnerSubject        string `json:"owner_subject"`
	ManagerID           string `json:"manager_id"`
	AuditID             string `json:"audit_id"`
	NotifiedCredentials int    `json:"notified_credentials"`
}

// AdminAssistantHandlers returns the four manager-owner/admin-share handlers keyed
// by their literal route patterns. The root package registers the literals so
// the hub route-inventory guards keep seeing exactly the frozen patterns.
func (h *Sharing) AdminAssistantHandlers() map[string]http.HandlerFunc {
	handlers := map[string]http.HandlerFunc{}
	wrap := func(fn func(http.ResponseWriter, *http.Request, managerOwnerStore, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ShareHeaders(w)
			if h.host.MemberRefuses(w) {
				return
			}
			ms := h.host.ManagerOwner()
			if ms == nil || h.host.HubID() == "" {
				apierr.WriteCode(w, http.StatusServiceUnavailable, "authority_unavailable", i18n.Err("sharing.unavailable"))
				return
			}
			admin, ok := h.host.AdminSession(w, r)
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			fn(w, r.WithContext(ctx), ms, admin.IDHash)
		}
	}
	failBinding := func(w http.ResponseWriter, err error) {
		if errors.Is(err, db.ErrEnrollmentConflict) {
			apierr.WriteCode(w, http.StatusConflict, "enrollment_conflict", i18n.Err("sharing.conflict"))
			return
		}
		apierr.WriteCode(w, http.StatusNotFound, "not_found", i18n.Err("sharing.not_found"))
	}

	handlers["GET /api/v1/admin/managers/{id}/owner"] = wrap(func(w http.ResponseWriter, r *http.Request, ms managerOwnerStore, _ string) {
		mgrID := r.PathValue("id")
		b, err := ms.ManagerOwnerBindingByID(r.Context(), h.host.HubID(), mgrID)
		if err != nil {
			failBinding(w, err)
			return
		}
		if b != nil {
			apierr.WriteJSON(w, b)
			return
		}
		if !h.isRegisteredManager(r.Context(), mgrID) {
			apierr.WriteCode(w, http.StatusNotFound, "not_found", i18n.Err("sharing.not_found"))
			return
		}
		apierr.WriteJSON(w, adminManagerOwnerStatus{
			ManagerID:       mgrID,
			OwnerSubject:    nil,
			BindingRevision: 0,
		})
	})

	handlers["PUT /api/v1/admin/managers/{id}/owner"] = wrap(func(w http.ResponseWriter, r *http.Request, ms managerOwnerStore, admin string) {
		var p struct {
			Subject  string `json:"owner_subject"`
			Expected int64  `json:"expected_revision"`
			Reason   string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		reason := strings.TrimSpace(p.Reason)
		if strings.TrimSpace(p.Subject) == "" || reason == "" || len(reason) > 1000 || p.Expected < 0 {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", i18n.Err("sharing.invalid_request"))
			return
		}
		out, err := ms.BindManagerOwner(r.Context(), h.host.HubID(), r.PathValue("id"), strings.TrimSpace(p.Subject), admin, reason, p.Expected)
		if err != nil {
			failBinding(w, err)
			return
		}
		apierr.WriteJSON(w, out)
	})

	handlers["DELETE /api/v1/admin/managers/{id}/owner"] = wrap(func(w http.ResponseWriter, r *http.Request, ms managerOwnerStore, admin string) {
		var p struct {
			Expected int64  `json:"expected_revision"`
			Reason   string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		reason := strings.TrimSpace(p.Reason)
		if reason == "" || len(reason) > 1000 || p.Expected < 1 {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", i18n.Err("sharing.invalid_request"))
			return
		}
		prior, err := ms.UnbindManagerOwner(r.Context(), h.host.HubID(), r.PathValue("id"), admin, reason, p.Expected)
		if err != nil {
			failBinding(w, err)
			return
		}
		apierr.WriteJSON(w, adminManagerOwnerStatus{
			ManagerID:       prior.ManagerID,
			OwnerSubject:    nil,
			BindingRevision: prior.Revision + 1,
		})
	})

	handlers["DELETE /api/v1/admin/shares/{share_id}"] = wrap(func(w http.ResponseWriter, r *http.Request, ms managerOwnerStore, admin string) {
		var p struct {
			ManagerID        string `json:"manager_id,omitempty"`
			ExpectedRevision int64  `json:"expected_revision"`
			Reason           string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		reason := strings.TrimSpace(p.Reason)
		if reason == "" || len(reason) > 1000 || p.ExpectedRevision < 1 {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", i18n.Err("sharing.invalid_request"))
			return
		}
		mgrID := strings.TrimSpace(p.ManagerID)
		if mgrID == "" {
			mgrs := h.host.SharingCapableManagers()
			if len(mgrs) == 1 {
				mgrID = mgrs[0]
			} else if owner := h.host.DevicesOwner(); slices.Contains(mgrs, owner) {
				mgrID = owner
			} else {
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_request", i18n.Err("sharing.invalid_request"))
				return
			}
		}
		connected, capable := h.host.ManagerPresence(mgrID)
		if !connected {
			h.shareTransportError(w, r, http.StatusServiceUnavailable, "authority_unavailable")
			return
		}
		if !capable {
			h.shareTransportError(w, r, http.StatusConflict, "manager_unsupported")
			return
		}
		caller := devicewire.Caller{
			Kind:         devicewire.CallerKindAdmin,
			Issuer:       h.host.HubID(),
			CredentialID: devicewire.CredentialID(admin),
			AdmissionID:  devicewire.AdmissionID(rand.Text()),
		}
		mgrBody, err := json.Marshal(map[string]any{
			"expected_revision": p.ExpectedRevision,
			"reason":            reason,
		})
		if err != nil {
			h.shareTransportError(w, r, http.StatusInternalServerError, "authority_unavailable")
			return
		}
		req := assistantwire.HTTPRequest{
			Method: http.MethodDelete,
			Path:   "/api/v1/admin/shares/" + r.PathValue("share_id"),
			Body:   mgrBody,
			Caller: &caller,
			Header: map[string][]string{
				"Content-Type":            {"application/json"},
				assistantwire.RoleHeader:  {string(caller.Kind)},
				assistantwire.AdminHeader: {"1"},
				"Accept-Language":         {string(h.host.RequestLang(r))},
			},
		}
		res, err := buswire.Call(r.Context(), h.host.ManagerCaller(mgrID), assistantwire.HTTPMethod, req)
		if err != nil {
			h.shareTransportError(w, r, http.StatusServiceUnavailable, "authority_unavailable")
			return
		}
		if res.Status >= 400 {
			var e struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(res.Body, &e)
			switch e.Code {
			case "revision_conflict", "share_changed", "not_found", "invalid_request":
			default:
				e.Code = "authority_unavailable"
			}
			h.shareTransportError(w, r, res.Status, e.Code)
			return
		}
		var out struct {
			ShareID      string `json:"share_id"`
			Revision     int64  `json:"revision"`
			Status       string `json:"status"`
			TargetKind   string `json:"target_kind"`
			OwnerSubject string `json:"owner_subject"`
			MachineID    string `json:"machine_id"`
			SessionID    string `json:"session_id"`
			SessionTitle string `json:"session_title"`
			AuditID      string `json:"audit_id"`
		}
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &out) != nil || out.ShareID == "" || out.AuditID == "" {
			h.shareTransportError(w, r, http.StatusBadGateway, "authority_unavailable")
			return
		}
		notified := h.notifyShareRevokedByAdmin(r.Context(), ms, out.OwnerSubject, out.TargetKind, out.ShareID, out.SessionTitle, out.MachineID, out.SessionID, reason)
		apierr.WriteJSON(w, adminShareRevokeResponse{
			ShareID:             out.ShareID,
			Revision:            out.Revision,
			Status:              out.Status,
			TargetKind:          out.TargetKind,
			OwnerSubject:        out.OwnerSubject,
			ManagerID:           mgrID,
			AuditID:             out.AuditID,
			NotifiedCredentials: notified,
		})
	})
	return handlers
}

func (h *Sharing) notifyShareRevokedByAdmin(ctx context.Context, ms managerOwnerStore, ownerSubject, targetKind, shareID, sessionTitle, machineID, sessionID, reason string) int {
	if ms == nil || ownerSubject == "" {
		return 0
	}
	creds, err := ms.OwnerSubjectActiveCredentials(ctx, h.host.HubID(), ownerSubject)
	if err != nil || len(creds) == 0 {
		return 0
	}
	allowed := make(map[string]bool, len(creds))
	for _, cid := range creds {
		if cid != "" {
			allowed[cid] = true
		}
	}
	if len(allowed) == 0 {
		return 0
	}
	build := func(l i18n.Lang) map[string]any {
		title := i18n.T(l, "sharing.admin_revoked_title")
		var body string
		if strings.TrimSpace(sessionTitle) != "" {
			key := "sharing.admin_revoked_body_agent"
			if targetKind == db.ShareTargetAssistant {
				key = "sharing.admin_revoked_body_assistant"
			}
			body = i18n.T(l, key, i18n.Args{
				"title":  i18n.Verbatim(sessionTitle),
				"reason": i18n.Verbatim(reason),
			})
		} else {
			body = i18n.T(l, "sharing.admin_revoked_body_untitled", i18n.Args{
				"reason": i18n.Verbatim(reason),
			})
		}
		return map[string]any{
			"aps": map[string]any{
				"alert": map[string]any{"title": title, "body": body},
				"sound": "default",
			},
			"kind":        "share_revoked_by_admin",
			"share_id":    shareID,
			"target_kind": targetKind,
			"machine_id":  machineID,
			"session_id":  sessionID,
		}
	}
	h.host.PushRevoke(build, "share_revoke:"+shareID, allowed)
	h.host.NotifyWS("share_revoked_by_admin", build, allowed)
	return len(allowed)
}
