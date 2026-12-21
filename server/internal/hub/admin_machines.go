package hub

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Machines admin page + hub.json machine-entry helpers moved to hub/httpauth/admin_handlers_machines.go. The root
// keeps the exact route literals here and the lowercase helpers the other root call sites/tests use.

var adminMachineID = httpauth.AdminMachineID

type adminMachine = httpauth.Machine
type adminMachinesView = httpauth.MachinesView

func machineEntries(o *jsonObject) ([]json.RawMessage, error) {
	return httpauth.MachineEntries(o)
}

func machineEntryID(raw json.RawMessage) string { return httpauth.MachineEntryID(raw) }

func setMachineField(o *jsonObject, id, key string, v any) error {
	return httpauth.SetMachineField(o, id, key, v)
}

func (h *Hub) adminMachines() []adminMachine { return h.adminCore().Machines() }

func (h *Hub) adminMachineRoutes(mux *http.ServeMux) {
	a := h.adminCore()
	mux.HandleFunc("GET /api/v1/admin/machines", a.HandleMachines)
	mux.HandleFunc("POST /api/v1/admin/machines/ssh/test", a.HandleMachinesSSHTest)
	mux.HandleFunc("POST /api/v1/admin/machines", a.HandleCreateMachine)
	mux.HandleFunc("PUT /api/v1/admin/machines/{id}", a.HandleRenameMachine)
	mux.HandleFunc("DELETE /api/v1/admin/machines/{id}", a.HandleDeleteMachine)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/connector", a.HandleMachineConnector)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/reconnect", a.HandleMachineReconnect)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/link-pair", a.HandleMachineLinkPair)
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineRevoke(w, r, h.machineRevokeDeps(), "admin", "admin")
	})
	mux.HandleFunc("POST /api/v1/admin/machines/{id}/unrevoke", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineUnrevoke(w, r, h.machineRevokeDeps(), "admin", "admin")
	})
	mux.HandleFunc("GET /api/v1/admin/machines/revoked", func(w http.ResponseWriter, r *http.Request) {
		httpauth.ServeMachineRevokedList(w, r, h.machineRevokeDeps())
	})
}
