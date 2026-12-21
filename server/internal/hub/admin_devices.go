package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Devices page + owner-sharing projection moved to hub/httpauth/admin_handlers_devices.go. The root keeps the exact
// route literals, the store-adapter accessors owner_subjects.go uses, qrRows for pairing.go and the memberRefuses
// method the other admin route files call.

type ownerBindingsStore = httpauth.OwnerBindingStore
type ownerAutoEnrollmentsStore = httpauth.OwnerAutoStore

func (h *Hub) ownerBindingsStore() ownerBindingsStore {
	s, _ := h.store.(ownerBindingsStore)
	return s
}

func (h *Hub) ownerAutoEnrollmentsStore() ownerAutoEnrollmentsStore {
	s, _ := h.store.(ownerAutoEnrollmentsStore)
	return s
}

type adminDeviceOwner = httpauth.DeviceOwner
type adminDevice = httpauth.Device
type adminDevicesResponse = httpauth.DevicesResponse

func deviceIneligibleReason(role, kind string) string {
	return httpauth.DeviceIneligibleReason(role, kind)
}

func deviceSharingOwner(tok db.DeviceToken, issuer string, binding *db.OwnerBinding) *adminDeviceOwner {
	return httpauth.DeviceSharingOwner(tok, issuer, binding)
}

func qrRows(text string) ([]string, int, error) { return httpauth.QRRows(text) }

func (h *Hub) memberRefuses(w http.ResponseWriter) bool {
	return h.adminCore().MemberRefuses(w)
}

func (h *Hub) adminDeviceRoutes(mux *http.ServeMux) {
	a := h.adminCore()
	mux.HandleFunc("GET /api/v1/admin/devices", a.HandleDevices)
	mux.HandleFunc("DELETE /api/v1/admin/devices/{id}", a.HandleDeleteDevice)
	mux.HandleFunc("POST /api/v1/admin/devices/pair", a.HandlePairDevice)
}
