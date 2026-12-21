package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The machines page lists the computers and their paths, including those reached through member hubs. Bodies are the
// exact root logic behind the MachineDeps seam.

var AdminMachineID = lazyre.New(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func adminMachineFrom(m proto.Machine, state string) Machine {
	a := Machine{ID: m.ID, Name: m.Name, Kind: m.Kind, Icon: m.Icon, SSHHost: m.SSHHost, Online: m.Online, Error: m.Error,
		Transport: m.Transport, NodeVersion: m.NodeVersion, NodeMismatch: m.NodeMismatch, OS: m.OS, Link: m.Link,
		Tailcat: m.Tailcat, LinkSwitch: m.LinkSwitch, State: state}
	if !m.LastSeen.IsZero() {
		at := m.LastSeen
		a.LastSeen = &at
	}
	return a
}

// Machines projects the admin machines list (the root adminMachines method body).
func (a *Admin) Machines() []Machine {
	d := a.d.Machines
	out := []Machine{}
	disk, diskPresent := d.DiskMachines()
	onDisk := map[string]bool{}
	for _, m := range disk {
		onDisk[m.ID] = true
	}
	listed := map[string]bool{}
	for _, m := range d.MachineList() {
		listed[m.ID] = true
		state := "active"
		mm := d.LocalMachine(m.ID)
		// Gone from hub.json: removed there, until the restart. Not one its manager keeps, which left hub.json for
		// that manager's own list (machines_kept.go), nor one only a member hub has.
		if diskPresent && !onDisk[m.ID] && d.KeptBy(m.ID) == "" && (mm == nil || !mm.Derived) {
			state = "pending_remove"
		}
		am := adminMachineFrom(m, state)
		am.HubID = m.HubID
		if mm != nil {
			am.Address, am.Proxy, am.Paths = mm.Address, machinecards.RedactProxy(mm.Proxy), mm.Paths
		}
		out = append(out, am)
	}
	// Entries the hub has that the manager has not reported (yet): connecting. An entry whose computer another one
	// has is that one's.
	for _, mc := range d.KnownEntries() {
		if listed[mc.ID] || d.MachineByID(mc.ID) != nil {
			continue
		}
		icon := mc.Icon
		if icon == "" {
			icon = "laptop"
		}
		out = append(out, Machine{ID: mc.ID, Name: mc.Name, Kind: mc.Kind, Icon: icon, SSHHost: mc.SSHHost,
			Tailcat: mc.TailcatAddr != "", Address: mc.Address, Proxy: machinecards.RedactProxy(mc.Proxy), State: "active"})
	}
	for _, m := range disk {
		if d.KnownEntry(m.ID) != nil {
			continue
		}
		icon := m.Icon
		if icon == "" {
			icon = "laptop"
		}
		out = append(out, Machine{ID: m.ID, Name: m.Name, Kind: m.Kind, Icon: icon, SSHHost: m.SSHHost,
			Tailcat: m.TailcatAddr != "", Address: m.Address, Proxy: machinecards.RedactProxy(m.Proxy), State: "pending_add"})
	}
	return out
}

// HandleMachines is GET /api/v1/admin/machines.
func (a *Admin) HandleMachines(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, MachinesView{
		Machines: a.Machines(),
		TLS:      a.d.Machines.LinkPairable(),
		SSHSetup: true,
		Restart:  a.d.Machines.PendingRestart(a.d.Machines.RequestLang(r)),
	})
}

// HandleMachinesSSHTest is POST /api/v1/admin/machines/ssh/test.
func (a *Admin) HandleMachinesSSHTest(w http.ResponseWriter, r *http.Request) {
	a.d.Machines.TestSSH(w, r, "admin")
}

// HandleCreateMachine is POST /api/v1/admin/machines.
func (a *Admin) HandleCreateMachine(w http.ResponseWriter, r *http.Request) {
	d := a.d.Machines
	var in struct {
		// Local machines execute on this registered manager, never on the carrier first.
		Manager  string          `json:"manager"`
		Config   json.RawMessage `json:"config"`
		Kind     string          `json:"kind"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Icon     string          `json:"icon"`
		SSHHost  string          `json:"ssh_host"`
		PairLink string          `json:"pair_link"`
		Address  string          `json:"address"`
		Proxy    string          `json:"proxy"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	// RawMessage keeps an explicit "null" as the bytes null; the old typed *MachineConfig decoded it to nil, identical
	// to an omitted config. Normalize it before the presence checks below.
	in.Config = normalizeConfigRaw(in.Config)
	mc := MachineConfigView{ID: strings.TrimSpace(in.ID), Name: strings.TrimSpace(in.Name), Kind: in.Kind, Icon: in.Icon}
	if mc.Kind != KindSSH && !AdminMachineID.MatchString(mc.ID) {
		writeErrCode(w, http.StatusBadRequest, "invalid_id", i18n.Err("hub-admin_machines.invalid_id"))
		return
	}
	if mc.ID != "" && d.IsMachineRevoked != nil && d.IsMachineRevoked(wireids.MachineID(mc.ID), "") {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	switch mc.Kind {
	case "local":
		if len(in.Config) > 0 {
			// The root adapter decodes the full config and reapplies the handler's identity overrides, matching the
			// original `local := *in.Config; local.ID/... = ...` copy.
		}
	case KindSSH:
		mc.SSHHost = in.SSHHost
	case "tailcat":
		writeErrCode(w, http.StatusBadRequest, "ssh_unsupported", i18n.Err("hub-admin_machines.ssh_unsupported"))
		return
	case KindLink:
	case KindService:
		if d.LocalMachine(mc.ID) != nil || d.KnownEntry(mc.ID) != nil {
			writeErrCode(w, http.StatusConflict, "exists", i18n.Err("hub-admin_machines.exists"))
			return
		}
		proxyURL := strings.TrimSpace(in.Proxy)
		if proxyURL != "" {
			if err := ValidProxy(proxyURL); err != nil {
				writeErrCode(w, http.StatusBadRequest, "invalid_proxy", err)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		addr, _, err := d.PairConnector(ctx, in.PairLink, mc.ID, in.Address, proxyURL)
		cancel()
		if err != nil {
			writeErrCode(w, http.StatusBadGateway, "pair_failed", err)
			return
		}
		mc.Address, mc.Proxy = addr, proxyURL
	default:
		writeErrCode(w, http.StatusBadRequest, "invalid_kind", errors.New("kind: local, link, service or ssh"))
		return
	}
	var addErr error
	if mc.Kind == "local" {
		addErr = d.AddOwnedLocalMachine(r.Context(), &mc, strings.TrimSpace(in.Manager), in.Config)
	} else if in.Manager != "" || len(in.Config) > 0 {
		addErr = d.RefuseAdd(http.StatusBadRequest, "invalid_config", errors.New("manager and config are only supported for local machines"))
	} else if mc.Kind == KindSSH {
		var id string
		id, addErr = d.AddSSHMachine(r.Context(), &mc, "admin")
		mc.ID = id
	} else {
		addErr = d.AddMachine(r.Context(), &mc, "admin")
	}
	if err := addErr; err != nil {
		// The nested local config is decoded against the root MachineConfig inside the seam. A decode failure is a
		// malformed request body (the pre-RawMessage outer decode rejected it with 400), not an internal failure.
		if isConfigJSONDecodeError(err) {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("bad JSON: "+err.Error()))
			return
		}
		d.WriteAddErr(w, err)
		return
	}
	var added Machine
	for _, m := range a.Machines() {
		if m.ID == mc.ID {
			added = m
		}
	}
	writeJSON(w, map[string]any{"machine": added, "restart": d.PendingRestart(d.RequestLang(r))})
}

// normalizeConfigRaw makes an explicit JSON null (or blank/whitespace-only) config equivalent to an omitted one:
// the field used to decode into *MachineConfig, where null and absent both left the pointer nil.
func normalizeConfigRaw(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return raw
}

// isConfigJSONDecodeError reports a JSON decoding failure for the nested local config object (wrong shape or field
// type). The seam decodes it against the root MachineConfig; these are request-body errors, unlike add/storage errors.
func isConfigJSONDecodeError(err error) bool {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &syntaxErr) || errors.As(err, &typeErr)
}

// HandleRenameMachine is PUT /api/v1/admin/machines/{id}.
func (a *Admin) HandleRenameMachine(w http.ResponseWriter, r *http.Request) {
	d := a.d.Machines
	var in struct {
		Name *string `json:"name"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	if in.Name == nil { // the name is the one thing to change here
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("name: the computer's new name (\"\": its id)"))
		return
	}
	name, err := d.RenameMachine(r.Context(), r.PathValue("id"), *in.Name, "admin", "admin")
	if err != nil {
		d.WriteAddErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": name})
}

// HandleDeleteMachine is DELETE /api/v1/admin/machines/{id}.
func (a *Admin) HandleDeleteMachine(w http.ResponseWriter, r *http.Request) {
	a.d.Machines.ServeRemove(w, r, "admin", "admin")
}

// HandleMachineConnector is POST /api/v1/admin/machines/{id}/connector.
func (a *Admin) HandleMachineConnector(w http.ResponseWriter, r *http.Request) {
	d := a.d.Machines
	id := r.PathValue("id")
	var in struct {
		PairLink string `json:"pair_link"`
		Address  string `json:"address"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	if d.IsMachineRevoked != nil && d.IsMachineRevoked(wireids.MachineID(id), "") {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	mc := d.KnownEntry(id)
	if mc == nil || mc.Kind != KindService {
		writeErrCode(w, http.StatusBadRequest, "not_service", errors.New("only a computer of kind service pairs a connector"))
		return
	}
	address := strings.TrimSpace(in.Address)
	if address == "" {
		address = mc.Address
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	addr, version, err := d.PairConnector(ctx, in.PairLink, id, address, mc.Proxy)
	if err != nil {
		writeErrCode(w, http.StatusBadGateway, "pair_failed", err)
		return
	}
	restart := false
	if addr != mc.Address {
		// One its manager keeps: changed in its list, connected again at once (machines_kept.go).
		if kept, err := d.EditKept(r.Context(), id, map[string]any{"address": addr}); kept {
			if err != nil {
				status, code := d.KeeperErr(err)
				writeErrCode(w, status, code, err)
				return
			}
		} else {
			err := EditHubJSON(a.d.Dir, func(o *JSONObject) error { return SetMachineField(o, id, "address", addr) })
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			restart = true
		}
	}
	writeJSON(w, map[string]any{"ok": true, "address": addr, "version": version, "restart_required": restart})
}

// HandleMachineReconnect is POST /api/v1/admin/machines/{id}/reconnect.
func (a *Admin) HandleMachineReconnect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if a.d.Machines.IsMachineRevoked != nil && a.d.Machines.IsMachineRevoked(wireids.MachineID(id), "") {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	m := a.d.Machines.LocalMachine(id)
	if m == nil {
		writeErrCode(w, http.StatusConflict, "not_active", errors.New("this machine connects after the hub restarts"))
		return
	}
	a.d.Machines.Reconnect(id)
	writeJSON(w, map[string]any{"ok": true})
}

// HandleMachineLinkPair is POST /api/v1/admin/machines/{id}/link-pair.
func (a *Admin) HandleMachineLinkPair(w http.ResponseWriter, r *http.Request) {
	d := a.d.Machines
	id := r.PathValue("id")
	if d.IsMachineRevoked != nil && d.IsMachineRevoked(wireids.MachineID(id), "") {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	mc := d.KnownEntry(id)
	if mc == nil {
		writeErrCode(w, http.StatusConflict, "not_active", errors.New("restart the hub first: it reads new machines when it starts"))
		return
	}
	if mc.Kind != KindLink {
		writeErrCode(w, http.StatusBadRequest, "not_link", errors.New("only a link machine pairs a Persona Link"))
		return
	}
	if !d.LinkPairable() {
		writeErrCode(w, http.StatusConflict, "tls_required", errors.New("Persona Link only uses TLS: turn on the TLS listener, "+
			"or put the hub behind an HTTPS reverse proxy (public_url)"))
		return
	}
	p, err := d.NewPairCode(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.logf("admin: persona-link pairing link for %q", id)
	d.MachineAudit(r.Context(), id, "code", "admin", nil)
	writeJSON(w, map[string]any{"pair_url": p.PairURL, "expires_at": p.ExpiresAt, "command": "persona-link pair '" + p.PairURL + "'"})
}

// --- hub.json machine entries (moved pure helpers) ---------------------------------------------------------------

// MachineEntries is hub.json's "machines", each entry as it is in the file.
func MachineEntries(o *JSONObject) ([]json.RawMessage, error) {
	var list []json.RawMessage
	if raw, ok := o.Get("machines"); ok && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, errors.New("hub.json machines is not a list")
		}
	}
	if list == nil {
		list = []json.RawMessage{}
	}
	return list, nil
}

// MachineEntryID reads one machine entry's id.
func MachineEntryID(raw json.RawMessage) string {
	var m struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &m)
	return m.ID
}

// SetMachineField sets one key of a hub.json machine entry, keeping the others as they are.
func SetMachineField(o *JSONObject, id, key string, v any) error {
	list, err := MachineEntries(o)
	if err != nil {
		return err
	}
	for i, raw := range list {
		if MachineEntryID(raw) != id {
			continue
		}
		entry, err := ParseJSONObject(raw)
		if err != nil {
			return err
		}
		if err := entry.Set(key, v); err != nil {
			return err
		}
		list[i] = entry.Marshal()
		return o.Set("machines", list)
	}
	return errors.New("hub.json has no such machine")
}

// Kind constants mirror the root's machine kinds without importing the root.
const (
	KindSSH     = "ssh"
	KindLink    = "link"
	KindService = "service"
)

// ValidProxy checks a socks5:// proxy for a service machine. The root keeps its own identical copy; this one is used
// by the moved handler.
func ValidProxy(proxyURL string) error {
	if proxyURL == "" {
		return nil
	}
	if !strings.HasPrefix(proxyURL, "socks5://") && !strings.HasPrefix(proxyURL, "socks5h://") ||
		strings.TrimPrefix(strings.TrimPrefix(proxyURL, "socks5h://"), "socks5://") == "" {
		return i18n.Err("hub-devices_link.bad_proxy")
	}
	return nil
}

// RefuseAdd is the root addMachineError constructor seam (Deps.Machines.RefuseAdd); the local helper below is only
// used by package tests if no seam is bound.
func RefuseAdd(status int, code string, err error) error {
	return &addRefusal{status: status, code: code, err: err}
}

type addRefusal struct {
	status int
	code   string
	err    error
}

func (e *addRefusal) Error() string { return e.err.Error() }
func (e *addRefusal) Unwrap() error { return e.err }
