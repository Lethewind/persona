// Package healthstatus writes Hub liveness responses and adds manager-owned GitHub readiness to authenticated reads.
//
//persona:layer library
package healthstatus

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// Metadata is the Hub-owned public and authenticated liveness metadata.
type Metadata struct {
	hubID           string
	hubName         string
	centerID        string
	tlsPort         int
	fp              string
	fpNext          string
	version         string
	features        []string
	build           update.Build
	updateConfirmed bool
}

// NewMetadata constructs Hub liveness metadata.
func NewMetadata(hubID, hubName, centerID string, tlsPort int, fp, fpNext, version string, features []string, build update.Build, updateConfirmed bool) Metadata {
	return Metadata{hubID: hubID, hubName: hubName, centerID: centerID, tlsPort: tlsPort, fp: fp, fpNext: fpNext,
		version: version, features: features, build: build, updateConfirmed: updateConfirmed}
}

// Principal is the non-secret part of a Hub credential needed by the health disclosure policy.
type Principal struct {
	id        string
	extension bool
	manager   string
}

// NewPrincipal constructs the non-secret authorization projection used by health.
func NewPrincipal(id string, extension bool, manager string) Principal {
	return Principal{id: id, extension: extension, manager: manager}
}

// AuthorizeFunc validates one presented credential without granting any additional route scope.
type AuthorizeFunc func(context.Context, string) (Principal, bool)

// ProofFunc validates a public extension's manager proof.
type ProofFunc func(*http.Request, string, string, string) bool

type center struct {
	HubID string `json:"hub_id"`
}

// Write answers liveness for everyone. Only a valid credential can add github_auth_status, and that response is never
// cacheable. Older or unavailable managers simply leave the optional field absent without changing the liveness result.
func Write(w http.ResponseWriter, r *http.Request, public bool, meta Metadata, authorize AuthorizeFunc, proof ProofFunc, caller buswire.Caller) {
	response := map[string]any{"ok": true, "hub_id": meta.hubID, "hub_name": meta.hubName, "tls_port": meta.tlsPort, "fp": meta.fp}
	if meta.fpNext != "" {
		response["fp_next"] = meta.fpNext
	}
	if meta.centerID != "" && meta.centerID != meta.hubID {
		response["center"] = center{HubID: meta.centerID}
	}
	if !public {
		response["version"], response["features"] = meta.version, meta.features
		response["channel"], response["build"] = meta.build.Channel, meta.build.Number
		// The commit it was built from ("-dirty" after it with changes not committed; "" when the build did not say):
		// a task is deployed only once this contains its PR's merge commit (assistant deploy_check.go, #3205).
		response["commit"] = meta.build.Commit
		response["protocol"], response["min_app_build"] = proto.Protocol, proto.MinAppBuild
		response["min_client_protocol"] = proto.MinClientProtocol
		response["update"] = map[string]any{"confirmed": meta.updateConfirmed} // the watchdog waits for this
	}
	if status, ok := read(r, public, authorize, proof, caller); ok {
		w.Header().Set("Cache-Control", "no-store")
		response["github_auth_status"] = status
	}
	apierr.WriteJSON(w, response)
}

func read(r *http.Request, public bool, authorize AuthorizeFunc, proof ProofFunc, caller buswire.Caller) (assistantwire.GitHubAuthStatus, bool) {
	tok, signed, cleaned := httpauth.Credential(r)
	if tok == "" || signed || authorize == nil || caller == nil {
		return assistantwire.GitHubAuthStatus{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	p, ok := authorize(ctx, tok)
	if !ok {
		return assistantwire.GitHubAuthStatus{}, false
	}
	if public {
		if p.id == "" {
			return assistantwire.GitHubAuthStatus{}, false
		}
		if p.extension {
			if proof == nil {
				return assistantwire.GitHubAuthStatus{}, false
			}
			proofValue, cleaned := httpauth.TakeManagerProof(cleaned)
			if !proof(cleaned, proofValue, tok, p.manager) {
				return assistantwire.GitHubAuthStatus{}, false
			}
		}
	}
	status, err := buswire.Call(ctx, caller, assistantwire.GitHubAuthStatusMethod, buswire.None{})
	if err != nil || !status.State.Valid() || status.CheckedAt.IsZero() {
		return assistantwire.GitHubAuthStatus{}, false
	}
	return status, true
}
