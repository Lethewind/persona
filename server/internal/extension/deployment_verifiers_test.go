package extension

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func deployVerifierItem(id string, envs, hosts, repos []string) map[string]any {
	it := map[string]any{
		"id":           id,
		"name":         "Acme Prod",
		"environments": envs,
	}
	if hosts != nil {
		it["hosts"] = hosts
	}
	if repos != nil {
		it["repositories"] = repos
	}
	return it
}

func deployVerifierContrib(items ...map[string]any) func(map[string]any) {
	return func(m map[string]any) { m["contributes"] = map[string]any{"deployment_verifiers": items} }
}

func deployVerifierManifest(t *testing.T, items ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"manifest_version": 1,
		"id":               "acme-deploy",
		"name":             "Acme Deploy",
		"version":          "1.0.0",
		"engines":          map[string]any{"extension_protocol": 1},
		"runtime":          map[string]any{"command": "bin/acme-deploy"},
		"contributes":      map[string]any{"deployment_verifiers": items},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDeploymentVerifiersPoint(t *testing.T) {
	p := Points["deployment_verifiers"]
	if p.Name != "deployment_verifiers" || p.Namespace != "deploy" || p.Version != 1 || !p.NeedsRPC || p.NeedsHTTP {
		t.Fatalf("point %+v", p)
	}
	m, err := Parse(with(t, deployVerifierContrib(
		deployVerifierItem("prod-host", []string{"prod", "staging"}, []string{"github.com"}, nil),
		deployVerifierItem("prod-repo", []string{"prod"}, nil, []string{"code.acme.test/team/api"}),
	)))
	if err != nil {
		t.Fatal(err)
	}
	got := m.DeploymentVerifiers()
	if len(got) != 2 || got[0].ID != "prod-host" || got[1].ID != "prod-repo" {
		t.Fatalf("unexpected verifiers: %+v", got)
	}
	wantScopes := []string{
		"prod:host:github.com",
		"prod:repo:code.acme.test/team/api",
		"staging:host:github.com",
	}
	if scopes := m.DeploymentVerifierScopes(); !slices.Equal(scopes, wantScopes) {
		t.Fatalf("scopes = %v, want %v", scopes, wantScopes)
	}
	if items := m.Items("deployment_verifiers"); !slices.Equal(items, []string{"prod-host", "prod-repo"}) {
		t.Fatalf("items = %v", items)
	}
	if got := (&Manifest{}).DeploymentVerifierScopes(); got != nil {
		t.Fatalf("empty manifest scopes = %v", got)
	}
}

func TestDeploymentVerifiersRefusals(t *testing.T) {
	makeEnvs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("env_%d", i)
		}
		return out
	}
	makeHosts := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("h%d.acme.test", i)
		}
		return out
	}
	makeRepos := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("code.acme.test/org/repo-%d", i)
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		items  []map[string]any
		ok     bool
		goOnly bool
	}{
		{"hosts only including github.com", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{"github.com", "gitlab.com"}, nil)}, true, false},
		{"repos only", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test/team/api"})}, true, false},
		{"both hosts and repos", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{"code.acme.test"}, []string{"github.com/acme/svc"})}, true, false},
		{"max 16 environments", []map[string]any{deployVerifierItem("v1", makeEnvs(16), []string{"code.acme.test"}, nil)}, true, false},
		{"max 16 hosts", []map[string]any{deployVerifierItem("v1", []string{"prod"}, makeHosts(16), nil)}, true, false},
		{"max 64 repos", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, makeRepos(64))}, true, false},
		{"80-char name", []map[string]any{{"id": "v1", "name": strings.Repeat("署", 80), "environments": []string{"prod"}, "hosts": []string{"code.acme.test"}}}, true, false},

		{"reserved local_hub environment", []map[string]any{deployVerifierItem("v1", []string{"local_hub"}, []string{"code.acme.test"}, nil)}, false, false},
		{"reserved local_hub mixed with valid env", []map[string]any{deployVerifierItem("v1", []string{"prod", "local_hub"}, []string{"code.acme.test"}, nil)}, false, false},
		{"empty environments", []map[string]any{deployVerifierItem("v1", []string{}, []string{"code.acme.test"}, nil)}, false, false},
		{"17 environments", []map[string]any{deployVerifierItem("v1", makeEnvs(17), []string{"code.acme.test"}, nil)}, false, false},
		{"duplicate environment", []map[string]any{deployVerifierItem("v1", []string{"prod", "prod"}, []string{"code.acme.test"}, nil)}, false, false},
		{"uppercase environment", []map[string]any{deployVerifierItem("v1", []string{"Prod"}, []string{"code.acme.test"}, nil)}, false, false},
		{"neither hosts nor repositories", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, nil)}, false, false},
		{"empty hosts without repositories", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{}, nil)}, false, false},
		{"17 hosts", []map[string]any{deployVerifierItem("v1", []string{"prod"}, makeHosts(17), nil)}, false, false},
		{"duplicate host", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{"code.acme.test", "code.acme.test"}, nil)}, false, false},
		{"wildcard host", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{"*.acme.test"}, nil)}, false, false},
		{"IP host", []map[string]any{deployVerifierItem("v1", []string{"prod"}, []string{"127.0.0.1"}, nil)}, false, false},
		{"65 repositories", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, makeRepos(65))}, false, false},
		{"duplicate repository", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test/a/b", "code.acme.test/a/b"})}, false, false},
		{"repository without path", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test"})}, false, false},
		{"repository with dotdot segment", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test/a/../b"})}, false, true},
		{"repository with IP host", []map[string]any{deployVerifierItem("v1", []string{"prod"}, nil, []string{"127.0.0.1/a/b"})}, false, true},
		{"blank name", []map[string]any{{"id": "v1", "name": "   ", "environments": []string{"prod"}, "hosts": []string{"code.acme.test"}}}, false, false},
		{"control char in name", []map[string]any{{"id": "v1", "name": "Acme\nProd", "environments": []string{"prod"}, "hosts": []string{"code.acme.test"}}}, false, false},
		{"intra-manifest same (env, host) clash", []map[string]any{
			deployVerifierItem("v1", []string{"prod"}, []string{"code.acme.test"}, nil),
			deployVerifierItem("v2", []string{"prod"}, []string{"code.acme.test"}, nil),
		}, false, true},
		{"intra-manifest same (env, repo) clash", []map[string]any{
			deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test/team/api"}),
			deployVerifierItem("v2", []string{"prod"}, nil, []string{"code.acme.test/team/api"}),
		}, false, true},
		{"intra-manifest different env same repo allowed", []map[string]any{
			deployVerifierItem("v1", []string{"prod"}, nil, []string{"code.acme.test/team/api"}),
			deployVerifierItem("v2", []string{"staging"}, nil, []string{"code.acme.test/team/api"}),
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := deployVerifierManifest(t, tc.items...)
			_, parseErr := Parse(raw)
			if tc.ok && parseErr != nil {
				t.Fatalf("Parse failed: %v", parseErr)
			}
			if !tc.ok && parseErr == nil {
				t.Fatalf("Parse unexpectedly succeeded")
			}
			if !tc.goOnly {
				schemaErr := wire.ValidateJSON("Manifest", raw)
				if tc.ok && schemaErr != nil {
					t.Fatalf("schema ValidateJSON failed: %v", schemaErr)
				}
				if !tc.ok && schemaErr == nil {
					t.Fatalf("schema ValidateJSON unexpectedly succeeded")
				}
			}
		})
	}
}

func TestDeploymentVerifiersClaimClashesAndLookup(t *testing.T) {
	mustParse := func(id string, items ...map[string]any) *Manifest {
		t.Helper()
		raw := with(t, func(m map[string]any) {
			m["id"] = id
			m["contributes"] = map[string]any{"deployment_verifiers": items}
		})
		m, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	extA := mustParse("ext-a", deployVerifierItem("v-a", []string{"prod"}, []string{"code.acme.test"}, nil))
	extBHostClash := mustParse("ext-b", deployVerifierItem("v-b", []string{"prod"}, []string{"code.acme.test"}, nil))
	extBRepoOK := mustParse("ext-b", deployVerifierItem("v-b", []string{"prod"}, nil, []string{"code.acme.test/team/api"}))
	extCEnvOK := mustParse("ext-c", deployVerifierItem("v-c", []string{"staging"}, []string{"code.acme.test"}, nil))
	extDRepoClash := mustParse("ext-d", deployVerifierItem("v-d", []string{"prod"}, nil, []string{"code.acme.test/team/api"}))

	if errs := claimClashes(extBHostClash, map[string]*Manifest{"ext-a": extA}); len(errs) == 0 {
		t.Fatal("expected cross-extension (env, host) clash")
	}
	if errs := claimClashes(extBRepoOK, map[string]*Manifest{"ext-a": extA}); len(errs) != 0 {
		t.Fatalf("host + exact repo on different extensions should coexist: %v", errs)
	}
	if errs := claimClashes(extCEnvOK, map[string]*Manifest{"ext-a": extA}); len(errs) != 0 {
		t.Fatalf("different environments on same host should coexist: %v", errs)
	}
	if errs := claimClashes(extDRepoClash, map[string]*Manifest{"ext-b": extBRepoOK}); len(errs) == 0 {
		t.Fatal("expected cross-extension (env, repo) clash")
	}

	reg := &Registry{
		extensions: map[string]*Extension{
			"ext-a": {Record: Record{ID: "ext-a", Enabled: true}, Full: extA, Manifest: extA},
			"ext-b": {Record: Record{ID: "ext-b", Enabled: true}, Full: extBRepoOK, Manifest: extBRepoOK},
			"ext-c": {Record: Record{ID: "ext-c", Enabled: false}, Full: extCEnvOK, Manifest: extCEnvOK},
		},
	}

	// Exact repo match takes precedence over host match.
	v, ok := reg.DeploymentVerifierFor("prod", "code.acme.test/team/api")
	if !ok || v.Extension != "ext-b" || v.Contribution != "v-b" || !v.On {
		t.Fatalf("exact repo lookup = %+v, %v", v, ok)
	}
	// Other repo on same host falls back to host match.
	v, ok = reg.DeploymentVerifierFor("prod", "code.acme.test/team/other")
	if !ok || v.Extension != "ext-a" || v.Contribution != "v-a" || !v.On {
		t.Fatalf("host lookup = %+v, %v", v, ok)
	}
	// Disabled verifier is still returned (On == false) so manager can fail-closed.
	v, ok = reg.DeploymentVerifierFor("staging", "code.acme.test/team/api")
	if !ok || v.Extension != "ext-c" || v.On {
		t.Fatalf("disabled lookup = %+v, %v", v, ok)
	}
	// Reserved local_hub never matches any plugin.
	if _, ok := reg.DeploymentVerifierFor("local_hub", "code.acme.test/team/api"); ok {
		t.Fatal("local_hub must never match an extension verifier")
	}
	// Unclaimed environment returns false.
	if _, ok := reg.DeploymentVerifierFor("canary", "code.acme.test/team/api"); ok {
		t.Fatal("unclaimed environment must return false")
	}
}

func TestDeploymentVerifiersPermissionDigestAndExplain(t *testing.T) {
	base, err := Parse(with(t, func(map[string]any) {}))
	if err != nil {
		t.Fatal(err)
	}
	withV1, err := Parse(with(t, deployVerifierContrib(
		deployVerifierItem("v1", []string{"prod"}, []string{"code.acme.test"}, nil),
	)))
	if err != nil {
		t.Fatal(err)
	}
	withV2, err := Parse(with(t, deployVerifierContrib(
		deployVerifierItem("v1", []string{"prod", "staging"}, []string{"code.acme.test"}, []string{"github.com/acme/api"}),
	)))
	if err != nil {
		t.Fatal(err)
	}

	if Digest(base) == Digest(withV1) {
		t.Fatal("adding deployment_verifiers must change permission digest")
	}
	if Digest(withV1) == Digest(withV2) {
		t.Fatal("expanding deployment_verifiers scopes must change permission digest")
	}
	cur := &Extension{Record: Record{ID: withV1.ID, Granted: withV1.Permissions}, Full: withV1}
	if !MorePermissions(cur, withV2) {
		t.Fatal("expanding deployment_verifiers scopes must trigger MorePermissions")
	}
	if MorePermissions(cur, withV1) {
		t.Fatal("unchanged deployment_verifiers scopes must not trigger MorePermissions")
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		lines := ExplainIn(lang, withV1)
		if !slices.ContainsFunc(lines, func(l PermissionLine) bool {
			return l.Key == "deployment_verifier" && strings.Contains(l.Detail, "prod@code.acme.test")
		}) {
			t.Fatalf("lang %s Explain missing deployment_verifier line: %+v", lang, lines)
		}
		added := AddedIn(lang, withV1, withV2)
		if !slices.ContainsFunc(added, func(l PermissionLine) bool {
			return l.Key == "deployment_verifier" && strings.Contains(l.Detail, "staging@code.acme.test")
		}) {
			t.Fatalf("lang %s Added missing new deployment_verifier scope: %+v", lang, added)
		}
	}
}
