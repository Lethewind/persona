package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// ExternalHub resolves the hub URL and optional SPKI pin(s) for an assistant process not bound via manager.json.
func ExternalHub(deploy, listen string) (hub, fingerprint, fingerprintNext string, err error) {
	hub = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_HUB"))
	if hub == "" {
		hub = managerconf.LocalHubURL(listen)
	}
	if deploy == "child" {
		return hub, "", "", nil
	}
	fingerprint = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_FINGERPRINT"))
	fingerprintNext = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT"))
	if fingerprint == "" {
		if fingerprintNext != "" {
			return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT_NEXT requires PERSONA_ASSISTANT_FINGERPRINT")
		}
		return hub, "", "", nil
	}
	if !link.ValidPin(fingerprint) {
		return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT is not a hub fingerprint: 43 characters of base64url, " +
			"the fp personad hub pair prints")
	}
	if fingerprintNext != "" && !link.ValidPin(fingerprintNext) {
		return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT_NEXT is not a hub fingerprint: 43 characters of base64url, " +
			"the fp personad hub pair prints")
	}
	if u, err := url.Parse(hub); err != nil || u.Scheme != "https" {
		return "", "", "", fmt.Errorf("PERSONA_ASSISTANT_FINGERPRINT pins an https hub, and PERSONA_ASSISTANT_HUB is %q", hub)
	}
	if fingerprintNext == fingerprint {
		fingerprintNext = ""
	}
	return hub, fingerprint, fingerprintNext, nil
}

// TokenTaken dials the hub's bus once with token and hangs up without handshaking: bus.ErrRevoked when refused,
// nil when accepted or unreachable.
func TokenTaken(ctx context.Context, hub, token string, client *http.Client, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ws, err := bus.Dial(ctx, hub, token, client)
	switch {
	case err == nil:
		_ = ws.Close(websocket.StatusNormalClosure, "token check")
		return nil
	case errors.Is(err, bus.ErrRevoked), errors.Is(err, bus.ErrRejected):
		return fmt.Errorf("%w (%v)", bus.ErrRevoked, err)
	}
	if logf != nil {
		logf("the hub did not answer (%v): starting; the bus connects when it can", err)
	}
	return nil
}

// PinnedHubClient constructs a live dual-pin HTTP/WS client for a pinned manager and returns a callback that
// validates authenticated (hub_fp, hub_fp_next) announcements, updates the live TLS pin set (closing idle
// connections on promotion), and atomically persists pin updates into configFile when bound.
func PinnedHubClient(hub, token, fp, fpNext, configFile string, logf func(string, ...any)) (*http.Client, func(announcedFP, announcedFPNext string)) {
	fp = strings.TrimSpace(fp)
	fpNext = strings.TrimSpace(fpNext)
	if fp == "" {
		return nil, nil
	}
	if fpNext == fp || (link.ValidPin(fp) && fpNext != "" && !link.ValidPin(fpNext)) {
		fpNext = ""
	}
	client, apply := link.PinnedLive(fp, fpNext)
	var mu sync.Mutex
	liveFP, liveFPNext := fp, fpNext
	persistedFP, persistedFPNext := fp, fpNext
	onPins := func(announcedFP, announcedFPNext string) {
		mu.Lock()
		defer mu.Unlock()
		prevFP := liveFP
		nextFP, nextFPNext, changed := apply(announcedFP, announcedFPNext)
		if changed {
			liveFP, liveFPNext = nextFP, nextFPNext
		}
		if configFile == "" || (liveFP == persistedFP && liveFPNext == persistedFPNext) {
			return
		}
		prevPersistedFP := persistedFP
		verifiedPrev := persistedFP
		if verifiedPrev == "" {
			verifiedPrev = prevFP
		}
		written, err := managerconf.UpdateHubPins(configFile, hub, token, verifiedPrev, liveFP, liveFPNext)
		if err != nil {
			if logf != nil {
				logf("hub TLS pin persist (%s): %v", configFile, err)
			}
			return
		}
		persistedFP, persistedFPNext = liveFP, liveFPNext
		if written && logf != nil {
			switch {
			case prevPersistedFP != liveFP:
				logf("hub TLS pin promoted to %s", liveFP)
			case liveFPNext != "":
				logf("hub TLS rotation staged next pin %s", liveFPNext)
			default:
				logf("hub TLS rotation cleared staged next pin")
			}
		}
	}
	return client, onPins
}

// DecodeDevicesPins extracts (hub_fp, hub_fp_next) from either a manager.hello reply (fromHello=true)
// or a devices.config event payload (fromHello=false).
func DecodeDevicesPins(raw json.RawMessage, fromHello bool) (fp, fpNext string, ok bool) {
	if len(raw) == 0 {
		return "", "", false
	}
	if fromHello {
		var h struct {
			Devices *struct {
				HubFP     string `json:"hub_fp"`
				HubFPNext string `json:"hub_fp_next"`
			} `json:"devices"`
		}
		if json.Unmarshal(raw, &h) != nil || h.Devices == nil || strings.TrimSpace(h.Devices.HubFP) == "" {
			return "", "", false
		}
		return strings.TrimSpace(h.Devices.HubFP), strings.TrimSpace(h.Devices.HubFPNext), true
	}
	var cfg struct {
		HubFP     string `json:"hub_fp"`
		HubFPNext string `json:"hub_fp_next"`
	}
	if json.Unmarshal(raw, &cfg) != nil || strings.TrimSpace(cfg.HubFP) == "" {
		return "", "", false
	}
	return strings.TrimSpace(cfg.HubFP), strings.TrimSpace(cfg.HubFPNext), true
}
