package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/rewind"
)

func (h *Hub) restoreSessionModel(w http.ResponseWriter, r *http.Request, m *Machine) {
	rewind.RestoreModel(w, r, rewindPort{h, m})
}

func (h *Hub) sessionFocus(w http.ResponseWriter, r *http.Request, m *Machine) {
	rewind.Focus(w, r, rewindPort{h, m}, optionalObject)
}
