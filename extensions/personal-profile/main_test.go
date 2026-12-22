package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func assertValidView(t *testing.T, v *wire.View, forbidden ...string) string {
	t.Helper()
	if !v.NoCache {
		t.Fatal("vault views must set no_cache")
	}
	if err := wire.CheckView(v); err != nil {
		raw, _ := json.MarshalIndent(v, "", "  ")
		t.Fatalf("wire.CheckView failed: %v\nview:\n%s", err, raw)
	}
	seen := make(map[string]bool)
	for _, a := range wire.Actions(v) {
		if a == nil || a.ID == "" {
			t.Fatalf("found empty action in view %q", v.Title)
		}
		if seen[a.ID] {
			t.Fatalf("duplicate action ID %q in view %q", a.ID, v.Title)
		}
		seen[a.ID] = true
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, secret := range forbidden {
		if secret != "" && strings.Contains(body, secret) {
			t.Fatalf("view %q leaked forbidden string %q", v.Title, secret)
		}
	}
	return body
}

func TestRenameManifestProjection(test *testing.T) {
	var source, runtime map[string]any
	if err := json.Unmarshal(authorManifest, &source); err != nil {
		test.Fatal(err)
	}
	if source["replaces"] != "personal-vault" {
		test.Fatalf("unexpected predecessor: %v", source["replaces"])
	}
	if err := json.Unmarshal(program().Manifest, &runtime); err != nil {
		test.Fatal(err)
	}
	for _, field := range []string{"replaces", "tags", "icon"} {
		if _, ok := source[field]; !ok {
			test.Errorf("source manifest is missing %s", field)
		}
		if _, ok := runtime[field]; ok {
			test.Errorf("runtime manifest exposes source-only %s", field)
		}
	}
}

func TestManifestAndHandshake(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var spec wire.Manifest
	if err := json.Unmarshal(manifest, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.ID != "personal-profile" || spec.Engines == nil || spec.Engines.ExtensionProtocol != 1 {
		t.Fatal("expected personal-profile with extension protocol 1")
	}
	if spec.Version != "0.4.0" || spec.Engines.Persona != ">=202612141557" {
		t.Fatalf("expected 0.4.0 to require Hub support for permissions.secrets, got %s on %s", spec.Version, spec.Engines.Persona)
	}
	if spec.Runtime == nil || spec.Runtime.Mode != "process" || spec.Runtime.RPC != "stdio" || !slices.Equal(spec.ActivationEvents, []string{"on_call"}) {
		t.Fatal("expected an on-demand local process speaking protocol 1 over stdio")
	}
	if spec.Permissions == nil || spec.Permissions.Secrets == nil || !slices.Equal(spec.Permissions.Secrets.Keys, []string{"vault_key"}) || spec.Upgrade != nil {
		t.Fatal("the release manifest must declare the vault_key permission and omit upgrade")
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Name != "vault_key" || spec.Secrets[0].Required || spec.Secrets[0].Hint != nil {
		t.Fatal("the setup page must work without a key and never show a hint")
	}
	if spec.Contributes == nil || len(spec.Contributes.UI) != 2 || spec.Contributes.UI[1].ID != "declarative" || spec.Contributes.UI[1].Placement != wire.PlacementExtensionPage {
		t.Fatal("expected a navigation page and a declarative fallback")
	}
	page := spec.Contributes.UI[0]
	if page.Placement != wire.PlacementNavPage || page.ID != spec.ID || page.Icon != "lock" || page.Title != spec.Name || spec.Name != "个人档案" || page.FallbackUI != "declarative" || page.WebBundle == nil {
		t.Fatal("expected the Personal Profile navigation page with lock icon, fallback_ui, and web_bundle")
	}
	init := exttest.Check(t, manifest, exttest.Serve(t, legacyProgram()))
	if init.Contributes != nil {
		t.Fatal("initialize must use all contributions from the manifest without a subset override")
	}
}

func TestFailClosedMissingInvalidWrongAndCorruptedVault(t *testing.T) {
	validKey := strings.Repeat("aB", 32)
	wrongKey := strings.Repeat("cD", 32)
	const viewer = wire.ViewerDeviceID("dev_0123456789ab")

	// 1. Missing or invalid key with empty data dir leaves dataDir completely empty.
	for _, tc := range []struct {
		name   string
		key    string
		locale string
		want   []string
	}{
		{"missing en", "", "en", []string{"Settings › Extensions › Personal Profile", "32 random bytes", "independent backup", "L1", "L2", "L3"}},
		{"missing zh", "", "zh-Hans", []string{"设置 › 扩展 › 个人档案", "本地加密密钥", "openssl rand -hex 32", "独立备份"}},
		{"short key", validKey[:62], "en", []string{"Invalid key", "64 hexadecimal digits"}},
		{"long key", validKey + "aa", "en", []string{"Invalid key"}},
		{"non-hex key", validKey[:63] + "!", "zh-Hans", []string{"密钥格式不正确", "十六进制"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dataDir string
			host := exttest.StartWith(t, manifest, exttest.Serve(t, legacyProgram()), func(params *wire.InitializeParams) {
				dataDir = params.Extension.DataDir
				if tc.key != "" {
					params.Secrets = map[string]string{"vault_key": tc.key}
				}
			})
			params := wire.UIParams{
				Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
				UIVersion: 6, Locale: tc.locale, ViewerDeviceID: viewer,
			}
			var view wire.View
			if err := host.Call("ui.render", params, &view); err != nil {
				t.Fatal(err)
			}
			body := assertValidView(t, &view, validKey[:16], string(viewer))
			if view.State != "" {
				t.Fatalf("blocked view must not emit state, got %q", view.State)
			}
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("missing %q in view body", w)
				}
			}
			entries, err := os.ReadDir(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("blocked setup must leave dataDir empty, found %d entries", len(entries))
			}
			actions := wire.Actions(&view)
			if len(actions) != 1 || actions[0].ID != "refresh" {
				t.Fatalf("expected only refresh action, got %+v", actions)
			}
			// Mutating action must be rejected when blocked.
			params.Action = "save_subject"
			var rpcErr *ext.Error
			if err := host.Call("ui.action", params, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "invalid" {
				t.Fatalf("blocked mutation: got %v, want invalid", err)
			}
		})
	}

	// 2. Existing vault.pv must NEVER be overwritten when key is missing, malformed, wrong, or file is corrupted/unsupported.
	seedVault := func(t *testing.T, dir string) []byte {
		t.Helper()
		st, err := store.Open(dir, validKey)
		if err != nil {
			t.Fatal(err)
		}
		svc := vault.NewService(st)
		if _, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{
			Subject: &vault.Subject{ID: "self", Kind: vault.Person, Title: "Sample User"},
		}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "vault.pv"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	for _, tc := range []struct {
		name   string
		key    string
		mutate func([]byte) []byte
		locale string
		want   []string
	}{
		{
			name:   "existing vault missing key",
			key:    "",
			locale: "zh-Hans",
			want:   []string{"资料库已锁定", "vault.pv", "绝不会静默新建"},
		},
		{
			name:   "existing vault invalid key format",
			key:    "not-hex",
			locale: "en",
			want:   []string{"Invalid key format", "not modified"},
		},
		{
			name:   "existing vault wrong key",
			key:    wrongKey,
			locale: "en",
			want:   []string{"Cannot unlock vault", "left the existing file intact"},
		},
		{
			name:   "tampered ciphertext",
			key:    validKey,
			mutate: func(b []byte) []byte { c := bytes.Clone(b); c[len(c)-1] ^= 0xff; return c },
			locale: "zh-Hans",
			want:   []string{"无法解锁资料库", "保留现有文件"},
		},
		{
			name:   "unsupported format version",
			key:    validKey,
			mutate: func(b []byte) []byte { c := bytes.Clone(b); c[7] = 99; return c },
			locale: "en",
			want:   []string{"Unsupported vault format", "untouched"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var expectedBytes []byte
			var vaultPath string
			host := exttest.StartWith(t, manifest, exttest.Serve(t, legacyProgram()), func(params *wire.InitializeParams) {
				expectedBytes = seedVault(t, params.Extension.DataDir)
				vaultPath = filepath.Join(params.Extension.DataDir, "vault.pv")
				if tc.mutate != nil {
					expectedBytes = tc.mutate(expectedBytes)
					if err := os.WriteFile(vaultPath, expectedBytes, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.key != "" {
					params.Secrets = map[string]string{"vault_key": tc.key}
				}
			})
			params := wire.UIParams{
				Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
				UIVersion: 6, Locale: tc.locale, ViewerDeviceID: viewer,
			}
			var view wire.View
			if err := host.Call("ui.render", params, &view); err != nil {
				t.Fatal(err)
			}
			body := assertValidView(t, &view, validKey[:16], wrongKey[:16], string(viewer), "Sample User")
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("missing %q in body", w)
				}
			}
			// Refresh must also keep the file untouched.
			params.Action = "refresh"
			var res wire.ActionResult
			if err := host.Call("ui.action", params, &res); err != nil {
				t.Fatal(err)
			}
			assertValidView(t, res.View, validKey[:16], wrongKey[:16], string(viewer))
			afterBytes, err := os.ReadFile(vaultPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(afterBytes, expectedBytes) {
				t.Fatal("fail-closed path modified or overwrote vault.pv")
			}
		})
	}
}

func TestPassphraseProbeUnlockManualAndIdleAutoLock(t *testing.T) {
	const (
		validKey   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		passphrase = "correct-horse-battery-staple"
		wrongPass  = "wrong-horse-battery-staple"
		viewer     = wire.ViewerDeviceID("dev_0123456789ab")
	)

	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	app := newVaultApp()
	app.now = func() time.Time { return now }

	var vaultPath string
	var initialBytes []byte
	host := exttest.StartWith(t, manifest, exttest.Serve(t, programWithApp(app)), func(params *wire.InitializeParams) {
		// Seed a passphrase-protected vault and intentionally OMIT vault_key from Secrets!
		st, err := store.Open(params.Extension.DataDir, validKey)
		if err != nil {
			t.Fatal(err)
		}
		svc := vault.NewService(st)
		v, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{
			Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Sample User"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_id", TemplateID: "identity", SubjectID: "subj_self", Title: "本人资料",
				Alias: "公开别名",
				Fields: map[string]string{
					"name":  "示例姓名",
					"alias": "小示",
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.EnablePassphrase(passphrase); err != nil {
			t.Fatal(err)
		}
		vaultPath = filepath.Join(params.Extension.DataDir, "vault.pv")
		initialBytes, err = os.ReadFile(vaultPath)
		if err != nil {
			t.Fatal(err)
		}
		params.Hub.Locale = "zh-Hans"
	})

	uiParams := func(action string, values map[string]string, state string) wire.UIParams {
		return wire.UIParams{
			Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
			UIVersion: 6, Locale: "zh-Hans", ViewerDeviceID: viewer,
			Action: action, Values: values, State: state,
		}
	}

	// 1. Initial render without vault_key must probe KeyModePassphrase and render unlock screen.
	var lockedView wire.View
	if err := host.Call("ui.render", uiParams("", nil, ""), &lockedView); err != nil {
		t.Fatalf("locked render failed: %v", err)
	}
	body := assertValidView(t, &lockedView, passphrase, wrongPass, validKey[:16], "示例姓名")
	if !strings.Contains(body, "Argon2id 主密码保护") || !strings.Contains(body, `"kind":"secret"`) {
		t.Fatalf("expected passphrase unlock screen with secret input, got: %s", body)
	}
	if lockedView.State != "" {
		t.Fatalf("locked view must not emit page state, got %q", lockedView.State)
	}

	// 2. While locked, UI mutations and MCP tools MUST fail closed!
	var rpcErr *ext.Error
	var blocked wire.ActionResult
	if err := host.Call("ui.action", uiParams("save_subject", map[string]string{"title": "X"}, ""), &blocked); err != nil {
		t.Fatal(err)
	}
	if blocked.View == nil || blocked.View.State != "" || findAction(blocked.View, "unlock") == nil {
		t.Fatal("locked mutation did not replace the page with the unlock view")
	}
	if err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "personalprofile_lookup",
		Args:         wire.MCPToolArguments(`{"query":"小示"}`),
	}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "locked" {
		t.Fatalf("locked MCP lookup: got %v, want locked", err)
	}
	if err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "personalprofile_prepare_draft",
		Args:         wire.MCPToolArguments(`{"template_id":"identity","title":"草稿","fields":{"alias":"测试"}}`),
	}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "locked" {
		t.Fatalf("locked MCP prepare_draft: got %v, want locked", err)
	}

	// 3. Empty and wrong passphrase must stay locked, keep vault.pv untouched, and NEVER echo input!
	var emptyRes wire.ActionResult
	if err := host.Call("ui.action", uiParams("unlock", map[string]string{"passphrase": "   "}, ""), &emptyRes); err != nil {
		t.Fatal(err)
	}
	emptyBody := assertValidView(t, emptyRes.View, passphrase, wrongPass)
	if !strings.Contains(emptyBody, "请输入主密码") {
		t.Fatalf("expected empty passphrase prompt, got: %s", emptyBody)
	}

	var wrongRes wire.ActionResult
	if err := host.Call("ui.action", uiParams("unlock", map[string]string{"passphrase": wrongPass}, ""), &wrongRes); err != nil {
		t.Fatal(err)
	}
	wrongBody := assertValidView(t, wrongRes.View, passphrase, wrongPass)
	if !strings.Contains(wrongBody, "主密码不正确") {
		t.Fatalf("expected wrong passphrase error notice, got: %s", wrongBody)
	}
	afterWrongBytes, err := os.ReadFile(vaultPath)
	if err != nil || !bytes.Equal(afterWrongBytes, initialBytes) {
		t.Fatal("failed unlock modified vault.pv")
	}

	// 4. Correct passphrase unlocks vault, loads full home, and allows L1 MCP lookup!
	var unlockRes wire.ActionResult
	if err := host.Call("ui.action", uiParams("unlock", map[string]string{"passphrase": passphrase}, ""), &unlockRes); err != nil {
		t.Fatalf("unlock failed: %v", err)
	}
	if unlockRes.Toast != "资料库已解锁" {
		t.Fatalf("unlock toast: got %q", unlockRes.Toast)
	}
	homeBody := assertValidView(t, unlockRes.View, passphrase, wrongPass)
	if !strings.Contains(homeBody, "小示") || !strings.Contains(homeBody, "立即锁定") {
		t.Fatalf("unlocked home missing My Card or lock button: %s", homeBody)
	}
	var toolRes wire.MCPToolCallResult
	if err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "personalprofile_lookup",
		Args:         wire.MCPToolArguments(`{"record_id":"rec_id","fields":["alias"]}`),
	}, &toolRes); err != nil || toolRes.Text != "小示" {
		t.Fatalf("unlocked MCP L1 lookup: got %+v, err=%v", toolRes, err)
	}

	// 5. One-tap manual lock immediately re-locks store and blocks MCP tools!
	var lockRes wire.ActionResult
	if err := host.Call("ui.action", uiParams("lock_now", nil, unlockRes.View.State), &lockRes); err != nil {
		t.Fatalf("lock_now failed: %v", err)
	}
	if lockRes.Toast != "资料库已锁定" {
		t.Fatalf("lock_now toast: got %q", lockRes.Toast)
	}
	assertValidView(t, lockRes.View, passphrase, "本人资料", "小示")
	if err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "personalprofile_lookup",
		Args:         wire.MCPToolArguments(`{"query":"小示"}`),
	}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "locked" {
		t.Fatalf("post-lock MCP lookup: got %v, want locked", err)
	}

	// 6. Unlock again, verify activity refreshes idle window, and 15m inactivity triggers lazy auto-lock!
	if err := host.Call("ui.action", uiParams("unlock", map[string]string{"passphrase": passphrase}, ""), &unlockRes); err != nil {
		t.Fatal(err)
	}
	// +10m: still unlocked and refreshes lastActive.
	now = now.Add(10 * time.Minute)
	var midView wire.View
	if err := host.Call("ui.render", uiParams("", nil, ""), &midView); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(assertValidView(t, &midView, passphrase), "小示") {
		t.Fatal("vault unexpectedly locked at 10m")
	}
	// +10m more (total 20m since unlock, only 10m since last activity): still unlocked!
	now = now.Add(10 * time.Minute)
	if err := host.Call("ui.render", uiParams("", nil, ""), &midView); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(assertValidView(t, &midView, passphrase), "小示") {
		t.Fatal("vault unexpectedly locked at 10m after refresh")
	}
	// +15m idle: must auto-lock lazily on next snapshot (MCP tool or render)!
	now = now.Add(15 * time.Minute)
	if err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "personalprofile_lookup",
		Args:         wire.MCPToolArguments(`{"query":"小示"}`),
	}, nil); !errors.As(err, &rpcErr) || rpcErr.Code != "locked" {
		t.Fatalf("idle-locked MCP lookup: got %v, want locked", err)
	}
	var autoLockedView wire.View
	if err := host.Call("ui.render", uiParams("", nil, ""), &autoLockedView); err != nil {
		t.Fatal(err)
	}
	autoBody := assertValidView(t, &autoLockedView, passphrase, "本人资料", "小示")
	if !strings.Contains(autoBody, "超过 15 分钟无操作") || !strings.Contains(autoBody, "Argon2id 主密码保护") {
		t.Fatalf("expected auto-lock notice on unlock screen, got: %s", autoBody)
	}
}
