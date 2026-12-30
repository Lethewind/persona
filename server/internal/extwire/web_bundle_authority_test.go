package extwire

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWebBundlePayloadEncodingBudget(t *testing.T) {
	payload := WebBundlePayload{Entry: "index.html", HTML: strings.Repeat("<", wire.WebBundlePageBytesMost)}
	encoded, err := payload.Encode()
	if err != nil || len(encoded) < 6*len(payload.HTML) {
		t.Fatalf("full page with JSON escaping: %d bytes, %v", len(encoded), err)
	}
	var decoded WebBundlePayload
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.HTML != payload.HTML {
		t.Fatalf("truncated payload: %v", err)
	}
	payload.HTML = strings.Repeat("<", WebBundlePayloadBytesMost/6+1)
	if encoded, err := payload.Encode(); err == nil || encoded != nil {
		t.Fatal("oversized payload returned to the client")
	}
}

func TestWebBundleActionContractWireCompatibility(t *testing.T) {
	for _, input := range []string{`[]`, `["preview"]`, `{"allowed_actions":["preview"]}`, `{"allowed_actions":null}`, `null`} {
		t.Run(input, func(t *testing.T) {
			var contract PageActionContract
			if err := json.Unmarshal([]byte(input), &contract); err != nil {
				t.Fatal(err)
			}
			if !contract.validFor(WebBundleStatic) || contract.validFor(WebBundlePrivileged) != (input != `null`) {
				t.Fatal("unexpected action contract validity")
			}
			encoded, err := json.Marshal(contract)
			if err != nil || string(encoded) != input {
				t.Fatalf("encoded action contract = %s, %v; want %s", encoded, err, input)
			}
		})
	}
	var missing PageSnapshot
	if err := json.Unmarshal([]byte(`{}`), &missing); err != nil || missing.ActionContract.validFor(WebBundleStatic) {
		t.Fatalf("missing action contract accepted: %v", err)
	}
}

func TestWebBundleOwnerBindingRequiresVerifiedSourceAndConsent(t *testing.T) {
	ref := PageSnapshotRef{Manager: "assistant", ExtensionID: "sample", PageID: "page"}
	digest := PageDigest(fmt.Sprintf("%x", sha256.Sum256(nil)))
	snapshot := PageSnapshot{Identity: PageSnapshotIdentity{PageSnapshotRef: ref, InstallID: "installed"},
		Digest: digest, ConsentDigest: digest, Tier: WebBundleStatic, ActionContract: NewPageActionContract(nil), Publisher: "official_signed"}
	ref.Owner = "owner"
	for _, source := range []WebBundleProvenance{"", "key_removed", "official", "future"} {
		snapshot.Provenance = source
		if _, ok := snapshot.ForOwner(ref); ok {
			t.Fatalf("accepted unverified provenance %q", source)
		}
	}
	for _, source := range []WebBundleProvenance{WebBundleUnsigned, WebBundleThirdPartySigned, WebBundleOfficialSigned} {
		snapshot.Provenance = source
		bound, ok := snapshot.ForOwner(ref)
		if !ok || bound.Provenance != source || bound.ConsentDigest != digest || bound.Digest == digest {
			t.Fatalf("wrong owner binding for %q: %+v", source, bound)
		}
	}
	snapshot.ConsentDigest = ""
	if _, ok := snapshot.ForOwner(ref); ok {
		t.Fatal("accepted missing consent digest")
	}
}

func TestWebBundleReviewOptionWireCompatibility(t *testing.T) {
	const old = `{"provider":"launcher.codex","model":"gpt-5.4","effort":"high","label":"Codex","default":true}`
	var option WebBundleReviewOption
	if err := json.Unmarshal([]byte(old), &option); err != nil {
		t.Fatal(err)
	}
	if encoded, err := json.Marshal(option); err != nil || string(encoded) != old {
		t.Fatalf("legacy option encoded as %s, %v", encoded, err)
	}
	option.Agent, option.MachineID = "codex", "fixture-computer"
	option.Models = []WebBundleReviewModel{
		{ID: "gpt-5.4", Name: "GPT 5.4", Efforts: []string{"low", "high"}, DefaultEffort: "low", Default: true},
		{ID: "fixture-small", NoEffort: true},
	}
	want := old[:len(old)-1] + `,"agent":"codex","machine_id":"fixture-computer","models":[` +
		`{"id":"gpt-5.4","name":"GPT 5.4","efforts":["low","high"],"default_effort":"low","default":true},` +
		`{"id":"fixture-small","no_effort":true}]}`
	if encoded, err := json.Marshal(option); err != nil || string(encoded) != want {
		t.Fatalf("catalog option encoded as %s, %v; want %s", encoded, err, want)
	}
}

func TestWebBundleRuntimeWireCompatibility(t *testing.T) {
	for _, tc := range []struct {
		value any
		wire  string
	}{
		{WebBundleActionResponse{}, `{}`},
		{WebBundleActionResponse{Toast: "Done", State: "extension state"}, `{"toast":"Done","state":"extension state"}`},
		{WebBundleRevokedEvent{Type: EventWebBundleGrantRevoked, Manager: "example", GrantID: "grant-id"},
			`{"type":"extensions.web_bundle_grant_revoked","manager":"example","grant_id":"grant-id"}`},
	} {
		encoded, err := json.Marshal(tc.value)
		if err != nil || string(encoded) != tc.wire {
			t.Errorf("encoded %T = %s (%v), want %s", tc.value, encoded, err, tc.wire)
		}
	}
	if !EventWebBundleGrantRevoked.Valid() || WebBundleEventType("").Valid() || WebBundleEventType("unknown").Valid() {
		t.Error("only the declared Web bundle event type should be valid")
	}
}

func TestWebBundleStatusInstanceGuardsNilGrant(t *testing.T) {
	base := WebBundleStatus{
		WebBundleIntent: WebBundleIntent{
			PageRevision: "rev-1",
			Digest:       "digest-1",
		},
		ActivationID:          "activation-1",
		BackendArtifactDigest: "backend-digest-1",
		State:                 WebBundlePendingOwner,
	}

	gotNil := base.Instance()
	wantNil := WebBundleInstance{
		WebBundleIntent:       base.WebBundleIntent,
		ActivationID:          base.ActivationID,
		GrantID:               "",
		BackendArtifactDigest: base.BackendArtifactDigest,
	}
	if gotNil != wantNil {
		t.Fatalf("Instance() with nil Grant = %+v, want %+v", gotNil, wantNil)
	}

	withGrant := base
	withGrant.State = WebBundleEnabled
	withGrant.Grant = &WebBundleGrant{ID: "grant-1"}
	gotGrant := withGrant.Instance()
	wantGrant := wantNil
	wantGrant.GrantID = "grant-1"
	if gotGrant != wantGrant {
		t.Fatalf("Instance() with Grant = %+v, want %+v", gotGrant, wantGrant)
	}
}
