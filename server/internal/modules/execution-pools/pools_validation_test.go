package executionpools

import (
	"cmp"
	"context"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// strictModelDecl wraps fakeDecl so Resolve mirrors production ExecDecl.Resolve:
// it validates non-empty models against CheckChannelModel, blocks unoffered
// models, and canonicalizes listed model/effort values.
type strictModelDecl struct {
	*fakeDecl
}

func (d *strictModelDecl) Resolve(spec proto.ExecutionSpec, machine string) execVerdict {
	v := d.fakeDecl.Resolve(spec, machine)
	if v.Blocked() {
		return v
	}
	resolved := v.Spec()
	displayName, chKnown, listed, modelOK, canonical, suffixEffort := d.CheckChannelModel(resolved.Channel, resolved.Model)
	if !chKnown {
		return fakeVerdict{
			spec:     resolved,
			launcher: v.Launcher(),
			blocked:  true,
			err:      i18n.Err("assistant-execution.reason_channel_unknown", i18n.Args{"channel": resolved.Channel}),
		}
	}
	if resolved.Model != "" {
		if listed {
			resolved.Model = canonical
			if resolved.Effort == "" {
				resolved.Effort = suffixEffort
			}
		} else if !modelOK {
			return fakeVerdict{
				spec:     resolved,
				launcher: v.Launcher(),
				blocked:  true,
				err: i18n.Err("assistant-execution.reason_model_not_offered", i18n.Args{
					"channel": cmp.Or(displayName, resolved.Channel),
					"model":   resolved.Model,
				}),
			}
		}
	}
	return fakeVerdict{spec: resolved, launcher: v.Launcher()}
}

func TestPinnedLauncherValidatesAndNormalizesModel(t *testing.T) {
	base := newFakeHost(t)
	base.decl.aliases["gw-codex-fast"] = proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}
	base.decl.aliases["custom-claude"] = proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("custom-claude")}
	base.decl.normalized = map[string]map[string]fakeModelMatch{
		"gw": {
			"m1-high": {canonical: "m1", suffixEffort: "high"},
		},
	}
	strict := &strictModelDecl{fakeDecl: base.decl}
	dh := &declOverrideHost{
		fakeHost: base,
		override: func(context.Context) execDecl { return strict },
	}
	svc := New(dh)
	ctx := context.Background()

	t.Run("rejects unoffered model when editing pool with launcher and full spec", func(t *testing.T) {
		body := `{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"gw","model":"bogus-model"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/edit-bad", body, "full"); code != http.StatusBadRequest {
			t.Fatalf("PUT edit-bad = %d %s, want 400", code, resp)
		}
	})

	t.Run("rejects unoffered model when creating pool with launcher only", func(t *testing.T) {
		body := `{"launcher":"gw-codex","spec":{"model":"bogus-model"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/pin-bad", body, "full"); code != http.StatusBadRequest {
			t.Fatalf("PUT pin-bad = %d %s, want 400", code, resp)
		}
	})

	t.Run("strips unlisted default model on pinned gateway launcher", func(t *testing.T) {
		for _, tc := range []struct {
			id   string
			body string
		}{
			{id: "pin-default-only", body: `{"launcher":"gw-codex","spec":{"model":"default"}}`},
			{id: "pin-default-full", body: `{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"gw","model":"default"}}`},
		} {
			if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/"+tc.id, tc.body, "full"); code != http.StatusOK {
				t.Fatalf("PUT %s = %d %s, want 200", tc.id, code, resp)
			}
			ep, ok := svc.lookupEffectivePool(ctx, tc.id)
			if !ok {
				t.Fatalf("pool %s not found after save", tc.id)
			}
			if ep.config.Spec.Model != "" || ep.config.Launcher != "gw-codex" {
				t.Fatalf("pool %s saved launcher=%q spec=%+v, want launcher=gw-codex model=\"\"", tc.id, ep.config.Launcher, ep.config.Spec)
			}
		}
	})

	t.Run("canonicalizes model and effort while preserving pinned sibling launcher", func(t *testing.T) {
		body := `{"launcher":"gw-codex-fast","spec":{"model":"m1-high"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/pin-norm", body, "full"); code != http.StatusOK {
			t.Fatalf("PUT pin-norm = %d %s, want 200", code, resp)
		}
		ep, ok := svc.lookupEffectivePool(ctx, "pin-norm")
		if !ok {
			t.Fatalf("pool pin-norm not found")
		}
		if ep.config.Launcher != "gw-codex-fast" || ep.config.Spec.Runtime != "codex" || ep.config.Spec.Channel != "gw" ||
			ep.config.Spec.Model != "m1" || ep.config.Spec.Effort != "high" {
			t.Fatalf("pool pin-norm = launcher=%q spec=%+v, want launcher=gw-codex-fast runtime=codex channel=gw model=m1 effort=high",
				ep.config.Launcher, ep.config.Spec)
		}
	})

	t.Run("pinned native launcher strips default when unreported and validates model when reported", func(t *testing.T) {
		body := `{"launcher":"codex","spec":{"model":"default"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/pin-native", body, "full"); code != http.StatusOK {
			t.Fatalf("PUT pin-native = %d %s, want 200", code, resp)
		}
		ep, ok := svc.lookupEffectivePool(ctx, "pin-native")
		if !ok || ep.config.Launcher != "codex" || ep.config.Spec.Channel != "native:codex" || ep.config.Spec.Model != "" {
			t.Fatalf("pool pin-native = %+v, want launcher=codex channel=native:codex model=\"\"", ep.config)
		}

		base.decl.channels["native:codex"] = map[string]bool{"o3": true}
		defer delete(base.decl.channels, "native:codex")
		badBody := `{"launcher":"codex","spec":{"model":"bogus-native"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/pin-native-bad", badBody, "full"); code != http.StatusBadRequest {
			t.Fatalf("PUT pin-native-bad = %d %s, want 400", code, resp)
		}
	})

	t.Run("pinned shell launcher allows custom models", func(t *testing.T) {
		body := `{"launcher":"custom-claude","spec":{"model":"custom-v1"}}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/pin-shell", body, "full"); code != http.StatusOK {
			t.Fatalf("PUT pin-shell = %d %s, want 200", code, resp)
		}
	})
}
