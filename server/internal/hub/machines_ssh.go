package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machineid"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

const kindSSH = "ssh"

func (h *Hub) machineSSHRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/machines/ssh/test", func(w http.ResponseWriter, r *http.Request) {
		who, ok := h.sshSetupDevice(w, r)
		if ok {
			h.testMachineSSH(w, r, trustActor(who))
		}
	})
	api.HandleFunc("POST /api/v1/machines/ssh", func(w http.ResponseWriter, r *http.Request) {
		who, ok := h.sshSetupDevice(w, r)
		if !ok {
			return
		}
		var in struct {
			SSHHost string `json:"ssh_host"`
			Name    string `json:"name"`
			ID      string `json:"id"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		mc := MachineConfig{Kind: kindSSH, SSHHost: in.SSHHost, Name: in.Name, ID: in.ID}
		if err := h.addSSHMachine(r.Context(), &mc, trustActor(who)); err != nil {
			writeAddMachineErr(w, err)
			return
		}
		writeJSON(w, map[string]string{"machine": mc.ID})
	})
}

// Unlike Admin's cookie session, the app must present a bearer explicitly. Do not accept a URL credential
// for this action, and reject cross-origin browser writes. The master token is usable only over loopback.
func (h *Hub) sshSetupDevice(w http.ResponseWriter, r *http.Request) (principal, bool) {
	who := principalOf(r.Context())
	if !mayTrust(who) || who.ID == "" && h.sourceOf(r) != sourceLoopback ||
		!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || r.Header.Get("Authorization") == "Bearer " {
		writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machines_ssh.device_forbidden"))
		return who, false
	}
	if code, err := adminWriteCheck(r); err != nil {
		writeErrCode(w, http.StatusForbidden, code, err)
		return who, false
	}
	return who, true
}

func (h *Hub) testMachineSSH(w http.ResponseWriter, r *http.Request, actor string) {
	var in devicewire.SSHProbeRequest
	if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if err := h.probeMachineSSH(r.Context(), in, machineid.Slug(in.Host, ""), actor); err != nil {
		writeAddMachineErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (h *Hub) addSSHMachine(ctx context.Context, mc *MachineConfig, actor string) error {
	in := devicewire.SSHProbeRequest{Host: mc.SSHHost}
	if !in.ValidHost() {
		return sshProbeError(devicewire.SSHProbeInvalidHost)
	}
	mc.ID = strings.TrimSpace(mc.ID)
	if mc.ID == "" {
		mc.ID = machineid.Slug(in.Host, "")
	}
	if h.isMachineRevoked(wireids.MachineID(mc.ID), "") {
		return refuseAdd(http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
	}
	if !adminMachineID.MatchString(mc.ID) {
		return refuseAdd(http.StatusBadRequest, "invalid_id", i18n.Err("hub-admin_machines.invalid_id"))
	}
	mc.Name = strings.TrimSpace(mc.Name)
	if mc.Name == "" && len(in.Host) <= maxMachineName {
		mc.Name = in.Host
	}
	if err := checkMachineName(mc.Name); err != nil {
		return err
	}
	// A test is never permission to skip the probe on a later add, including a direct API call.
	if err := h.probeMachineSSH(ctx, in, mc.ID, actor); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.addMachine(mc, actor); err != nil {
		return err
	}
	h.machineAudit(ctx, mc.ID, "ssh_add", actor, nil)
	return nil
}

func (h *Hub) probeMachineSSH(ctx context.Context, in devicewire.SSHProbeRequest, id, actor string) error {
	if !in.ValidHost() {
		return sshProbeError(devicewire.SSHProbeInvalidHost)
	}
	// The built-in manager is on the hub machine and owns a new SSH entry. Use its SSH account and configuration
	// for the probe too. An older or disconnected manager must not turn a failed probe into a saved computer.
	var outcome devicewire.SSHProbeOutcome
	if owner := h.devicesOwner(); h.managerCan(owner, devicewire.SSHProbeCapability) {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		reply, err := buswire.Call(probeCtx, h.managerCaller(owner), devicewire.SSHProbeMethod, in)
		switch {
		case probeCtx.Err() != nil:
			outcome = devicewire.SSHProbeTimeout
		case err == nil:
			outcome = reply.Outcome
		}
		cancel()
	}
	failure := sshProbeError(outcome)
	result := string(devicewire.SSHProbeOK)
	if failure != nil {
		result = failure.code
	}
	detail, _ := json.Marshal(map[string]string{"result": result})
	h.machineAudit(ctx, id, "ssh_test", actor, detail)
	if failure != nil {
		return failure
	}
	return nil
}

func sshProbeError(outcome devicewire.SSHProbeOutcome) *addMachineError {
	status := http.StatusBadGateway
	switch outcome {
	case devicewire.SSHProbeOK:
		return nil
	case devicewire.SSHProbeInvalidHost:
		status = http.StatusBadRequest
	case devicewire.SSHProbeTimeout:
		status = http.StatusGatewayTimeout
	case devicewire.SSHProbeMissing:
		status = http.StatusServiceUnavailable
	case devicewire.SSHProbeHostKey, devicewire.SSHProbeAuthentication, devicewire.SSHProbeResolve,
		devicewire.SSHProbeRefused, devicewire.SSHProbeUnreachable, devicewire.SSHProbeFailed:
	default:
		status, outcome = http.StatusServiceUnavailable, "ssh_unavailable"
	}
	code := string(outcome)
	return refuseAdd(status, code, i18n.Err("hub-machines_ssh."+code))
}
