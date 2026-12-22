package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestManifestExtensionPageAndConfirmationContract validates both source and packaged manifests
// against Persona's embedded Manifest JSON Schema and Hub's points.go semantic rules:
//   - UI placement is extension_page (never nav_page), with no nav_page-only fields (icon/icon_color/group)
//   - Connector contribution stays intact with personaphone_* agent_tools so all 11 MCP tools remain exposed
//   - confirm_always is removed so require_confirmation is the single unambiguous confirmation switch
func TestManifestExtensionPageAndConfirmationContract(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", authorManifest); err != nil {
		t.Fatalf("authorManifest failed ValidateJSON(Manifest): %v", err)
	}
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatalf("packaged manifest failed ValidateJSON(Manifest): %v", err)
	}

	for label, raw := range map[string][]byte{"author": authorManifest, "packaged": manifest} {
		var parsed struct {
			ID          string `json:"id"`
			Version     string `json:"version"`
			Contributes struct {
				Connectors []struct {
					ID            string   `json:"id"`
					Capabilities  []string `json:"capabilities"`
					AgentTools    []string `json:"agent_tools"`
					ConfirmAlways []string `json:"confirm_always"`
				} `json:"connectors"`
				UI []map[string]any `json:"ui"`
			} `json:"contributes"`
			Configuration struct {
				Properties map[string]struct {
					Type    string `json:"type"`
					Default any    `json:"default"`
				} `json:"properties"`
			} `json:"configuration"`
			Permissions struct {
				Network []any    `json:"network"`
				Hub     []string `json:"hub"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("%s manifest unmarshal: %v", label, err)
		}
		if parsed.ID != "persona-phone" || parsed.Version != "0.4.13" {
			t.Fatalf("%s manifest unexpected id/version: %s %s", label, parsed.ID, parsed.Version)
		}
		if len(parsed.Contributes.UI) != 1 {
			t.Fatalf("%s manifest expected 1 UI entry, got %d", label, len(parsed.Contributes.UI))
		}
		ui := parsed.Contributes.UI[0]
		if ui["id"] != pageUI {
			t.Fatalf("%s manifest ui.id=%v, want %q", label, ui["id"], pageUI)
		}
		if ui["placement"] != "extension_page" {
			t.Fatalf("%s manifest ui.placement=%v, want extension_page", label, ui["placement"])
		}
		for _, navOnly := range []string{"icon", "icon_color", "group"} {
			if _, exists := ui[navOnly]; exists {
				t.Fatalf("%s manifest extension_page must not set nav_page-only key %q (Hub points.go rejects it)", label, navOnly)
			}
		}
		if len(parsed.Contributes.Connectors) != 1 {
			t.Fatalf("%s manifest expected 1 connector, got %d", label, len(parsed.Contributes.Connectors))
		}
		conn := parsed.Contributes.Connectors[0]
		if conn.ID != connectorID || !slices.Equal(conn.Capabilities, []string{"status", "tools", "actions"}) {
			t.Fatalf("%s manifest unexpected connector: %+v", label, conn)
		}
		if !slices.Equal(conn.AgentTools, []string{"personaphone_*"}) {
			t.Fatalf("%s manifest unexpected agent_tools: %+v", label, conn.AgentTools)
		}
		if len(conn.ConfirmAlways) != 0 {
			t.Fatalf("%s manifest must not set confirm_always (converged onto require_confirmation): %+v", label, conn.ConfirmAlways)
		}
		reqConf, ok := parsed.Configuration.Properties["require_confirmation"]
		if !ok || reqConf.Type != "boolean" || reqConf.Default != true {
			t.Fatalf("%s manifest require_confirmation setting invalid: %+v", label, reqConf)
		}
		if len(parsed.Permissions.Network) != 0 || !slices.Equal(parsed.Permissions.Hub, []string{"models", "device.relay:phone_control", "assistant.events"}) {
			t.Fatalf("%s manifest unexpected permissions: %+v", label, parsed.Permissions)
		}
	}
}

// TestRequireConfirmationSingleSwitchToolExposure verifies that all 11 personaphone_* MCP tools
// are cleanly exposed in both require_confirmation=true (7 read + 4 gated actions) and
// require_confirmation=false (11 direct tools, 0 actions), without losing any tool or prefix.
func TestRequireConfirmationSingleSwitchToolExposure(t *testing.T) {
	wantAll := []string{
		"personaphone_list_devices",
		"personaphone_doctor",
		"personaphone_device_state",
		"personaphone_task_status",
		"personaphone_wait_task",
		"personaphone_list_tasks",
		"personaphone_export_task",
		"personaphone_run_task",
		"personaphone_answer",
		"personaphone_steer_task",
		"personaphone_cancel_task",
	}
	wantWrite := []string{
		"personaphone_run_task",
		"personaphone_answer",
		"personaphone_steer_task",
		"personaphone_cancel_task",
	}

	extractNames := func(t *testing.T, raw any) []string {
		t.Helper()
		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON("ConnectorTools", b); err != nil {
			t.Fatalf("ConnectorTools schema validation failed: %v\n%s", err, string(b))
		}
		var out struct {
			Tools []tool `json:"tools"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(out.Tools))
		for _, tl := range out.Tools {
			names = append(names, tl.Name)
		}
		return names
	}

	// Mode A: require_confirmation = true (default)
	hub := newFakeDeviceRelayHub(sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true))
	aConfirm := newApp()
	if _, err := aConfirm.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": true}), hub); err != nil {
		t.Fatal(err)
	}
	readRes, err := aConfirm.connector(context.Background(), "tools.list", mustJSON(map[string]any{"contribution": connectorID}))
	if err != nil {
		t.Fatal(err)
	}
	actRes, err := aConfirm.connector(context.Background(), "actions.list", mustJSON(map[string]any{"contribution": connectorID}))
	if err != nil {
		t.Fatal(err)
	}
	readNames := extractNames(t, readRes)
	actNames := extractNames(t, actRes)
	if len(readNames) != 8 || len(actNames) != 4 {
		t.Fatalf("confirm=true: expected 8 read + 4 actions, got %d + %d (%v / %v)", len(readNames), len(actNames), readNames, actNames)
	}
	for _, w := range wantWrite {
		if !slices.Contains(actNames, w) || slices.Contains(readNames, w) {
			t.Fatalf("confirm=true: write tool %s must be exclusively in actions.list", w)
		}
	}
	combined := append(slices.Clone(readNames), actNames...)
	for _, name := range wantAll {
		if !slices.Contains(combined, name) {
			t.Fatalf("confirm=true: missing MCP tool %s", name)
		}
	}
	// Attempting to call a write tool via tools.call while require_confirmation=true must be refused
	if _, err := aConfirm.connector(context.Background(), "tools.call", mustJSON(map[string]any{
		"contribution": connectorID,
		"name":         "personaphone_run_task",
		"args":         map[string]any{"goal": "测试拒绝绕过确认"},
	})); err == nil || !strings.Contains(err.Error(), "require_confirmation") {
		t.Fatalf("expected tools.call refusal for write tool when require_confirmation=true, got err=%v", err)
	}

	// Mode B: require_confirmation = false
	aDirect := newApp()
	if _, err := aDirect.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	directReadRes, err := aDirect.connector(context.Background(), "tools.list", mustJSON(map[string]any{"contribution": connectorID}))
	if err != nil {
		t.Fatal(err)
	}
	directActRes, err := aDirect.connector(context.Background(), "actions.list", mustJSON(map[string]any{"contribution": connectorID}))
	if err != nil {
		t.Fatal(err)
	}
	directTools := extractNames(t, directReadRes)
	directActions := extractNames(t, directActRes)
	if len(directTools) != 12 || len(directActions) != 0 {
		t.Fatalf("confirm=false: expected 12 tools + 0 actions, got %d + %d", len(directTools), len(directActions))
	}
	for _, name := range wantAll {
		if !slices.Contains(directTools, name) {
			t.Fatalf("confirm=false: missing MCP tool %s", name)
		}
	}
}

// TestExtensionPageViewSchemaAndPlatformBoundaryCopy exercises ui.render and ui.action across
// placements (extension_page / plugin_page), platforms (android / web / ios / mac), locales
// (zh-Hans / en), UI versions (1 / 2 / 6), and single vs multi-device setups, validating every
// emitted View and ActionResult against wire.CheckViewJSON / wire.ValidateJSON.
func TestExtensionPageViewSchemaAndPlatformBoundaryCopy(t *testing.T) {
	dev1 := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
	dev2 := sampleDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1", false, true)

	t.Run("SingleDeviceAndMultiDevicePlatformCopyBilingual", func(t *testing.T) {
		cases := []struct {
			name        string
			devices     []wire.DeviceRelayDevice
			platform    string
			locale      string
			placement   string
			uiVersion   int
			requireConf bool
			wantTokens  []string
		}{
			{
				name:        "android_single_zh",
				devices:     []wire.DeviceRelayDevice{dev1},
				platform:    "android",
				locale:      "zh-Hans",
				placement:   "extension_page",
				uiVersion:   6,
				requireConf: true,
				wantTokens:  []string{"ID: dev_demo_1", "当前在手机端查看", "设置 › 连接器 › 这台手机", "先开启「远程屏幕操控」", "ext-confirm-policy", "已开启"},
			},
			{
				name:        "android_multi_zh",
				devices:     []wire.DeviceRelayDevice{dev1, dev2},
				platform:    "android",
				locale:      "zh-Hans",
				placement:   "extension_page",
				uiVersion:   6,
				requireConf: true,
				wantTokens:  []string{"共 2 台在线手机", "ID: dev_demo_1", "ID: dev_demo_2", "区分本机与远端手机", "设置 › 连接器 › 这台手机", "先开启「远程屏幕操控」"},
			},
			{
				name:        "web_remote_zh",
				devices:     []wire.DeviceRelayDevice{dev1, dev2},
				platform:    "web",
				locale:      "zh-Hans",
				placement:   "extension_page",
				uiVersion:   6,
				requireConf: false,
				wantTokens:  []string{"当前为远端查看", "设置 › 连接器 › 这台手机", "先开启「远程屏幕操控」", "直接下发"},
			},
			{
				name:        "android_multi_en_v2",
				devices:     []wire.DeviceRelayDevice{dev1, dev2},
				platform:    "android",
				locale:      "en",
				placement:   "extension_page",
				uiVersion:   2,
				requireConf: true,
				wantTokens:  []string{"Viewing on Android (2 phones online", "ID: dev_demo_1", "ID: dev_demo_2", "Settings › Connectors › This Phone", "enable Remote Screen Control first", "Confirm ON"},
			},
			{
				name:        "ios_remote_en_legacy_v1_plugin_page",
				devices:     []wire.DeviceRelayDevice{dev1},
				platform:    "ios",
				locale:      "en",
				placement:   "plugin_page",
				uiVersion:   1,
				requireConf: false,
				wantTokens:  []string{"Remote view (read-only", "Settings › Connectors › This Phone", "enable Remote Screen Control first", "Direct dispatch"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				hub := newFakeDeviceRelayHub(tc.devices...)
				a := newApp()
				if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{
					"default_wait_seconds": 25,
					"require_confirmation": tc.requireConf,
				}), hub); err != nil {
					t.Fatal(err)
				}
				v, err := a.render(context.Background(), &ext.UIRequest{
					UIParams: wire.UIParams{
						Contribution: pageUI,
						Placement:    tc.placement,
						Platform:     tc.platform,
						Locale:       tc.locale,
						UIVersion:    tc.uiVersion,
					},
				})
				if err != nil {
					t.Fatalf("render failed: %v", err)
				}
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckViewJSON(raw); err != nil {
					t.Fatalf("CheckViewJSON failed: %v\n%s", err, string(raw))
				}
				body := string(raw)
				// View itself never uses LinkComponent or assistant-only Action.Open for persona:// links;
				// instead, Android exposes a standard button whose ui.action returns ActionResult.open_url.
				if strings.Contains(body, `"open_url"`) || strings.Contains(body, "persona://settings/connectors/phone") {
					t.Fatalf("view must not embed raw open_url deeplink directly in View JSON:\n%s", body)
				}
				wantOpenBtn := strings.EqualFold(tc.platform, "android")
				hasOpenBtn := strings.Contains(body, `"btn-open-phone-settings"`) && strings.Contains(body, `"open_phone_settings"`)
				if hasOpenBtn != wantOpenBtn {
					t.Fatalf("platform=%q open-phone-settings button presence = %v, want %v:\n%s", tc.platform, hasOpenBtn, wantOpenBtn, body)
				}
				for _, want := range tc.wantTokens {
					if !strings.Contains(body, want) {
						t.Fatalf("view missing expected token %q:\n%s", want, body)
					}
				}
			})
		}
	})

	t.Run("AndroidOpenPhoneSettingsButtonAndAction", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			devices     []wire.DeviceRelayDevice
			platform    string
			locale      string
			wantBtn     bool
			wantBtnText string
		}{
			{
				name:        "android_overview_zh",
				devices:     []wire.DeviceRelayDevice{dev1, dev2},
				platform:    "android",
				locale:      "zh-Hans",
				wantBtn:     true,
				wantBtnText: "打开「这台手机」设置",
			},
			{
				name:        "android_overview_en",
				devices:     []wire.DeviceRelayDevice{dev1},
				platform:    "android",
				locale:      "en",
				wantBtn:     true,
				wantBtnText: "Open 'This phone' settings",
			},
			{
				name:        "android_empty_zh",
				devices:     nil,
				platform:    "android",
				locale:      "zh-Hans",
				wantBtn:     true,
				wantBtnText: "打开「这台手机」设置",
			},
			{
				name:        "android_empty_en",
				devices:     nil,
				platform:    "android",
				locale:      "en",
				wantBtn:     true,
				wantBtnText: "Open 'This phone' settings",
			},
			{
				name:     "web_overview_no_button",
				devices:  []wire.DeviceRelayDevice{dev1},
				platform: "web",
				locale:   "zh-Hans",
				wantBtn:  false,
			},
			{
				name:     "ios_overview_no_button",
				devices:  []wire.DeviceRelayDevice{dev1},
				platform: "ios",
				locale:   "en",
				wantBtn:  false,
			},
			{
				name:     "mac_empty_no_button",
				devices:  nil,
				platform: "mac",
				locale:   "en",
				wantBtn:  false,
			},
			{
				name:     "unknown_platform_no_button",
				devices:  []wire.DeviceRelayDevice{dev1},
				platform: "",
				locale:   "zh-Hans",
				wantBtn:  false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub := newFakeDeviceRelayHub(tc.devices...)
				a := newApp()
				if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", nil), hub); err != nil {
					t.Fatal(err)
				}
				v, err := a.render(context.Background(), &ext.UIRequest{
					UIParams: wire.UIParams{
						Contribution: pageUI,
						Placement:    "extension_page",
						Platform:     tc.platform,
						Locale:       tc.locale,
						UIVersion:    6,
					},
				})
				if err != nil {
					t.Fatalf("render failed: %v", err)
				}
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckViewJSON(raw); err != nil {
					t.Fatalf("CheckViewJSON failed: %v\n%s", err, string(raw))
				}
				var foundBtn *wire.Component
				for _, sec := range v.Sections {
					for i := range sec.Items {
						if sec.Items[i].Key == "btn-open-phone-settings" {
							foundBtn = &sec.Items[i]
						}
					}
				}
				if tc.wantBtn {
					if foundBtn == nil {
						t.Fatalf("expected btn-open-phone-settings on platform=%q:\n%s", tc.platform, string(raw))
					}
					if foundBtn.Type != wire.ComponentButton || foundBtn.Title != tc.wantBtnText || foundBtn.Action == nil || foundBtn.Action.ID != actionOpenPhoneSettings {
						t.Fatalf("unexpected open-phone-settings button: %+v", foundBtn)
					}
				} else if foundBtn != nil {
					t.Fatalf("must not emit btn-open-phone-settings on platform=%q: %+v", tc.platform, foundBtn)
				}
			})
		}

		// Invoking the open_phone_settings action returns the exact whitelisted persona:// URL.
		hub := newFakeDeviceRelayHub(dev1)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", nil), hub); err != nil {
			t.Fatal(err)
		}
		res, err := a.action(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Contribution: pageUI,
				Placement:    "extension_page",
				Platform:     "android",
				Locale:       "zh-Hans",
				UIVersion:    6,
				Action:       actionOpenPhoneSettings,
			},
		})
		if err != nil {
			t.Fatalf("action(%s) failed: %v", actionOpenPhoneSettings, err)
		}
		if res == nil || res.OpenURL != phoneConnectorSettingsURL || res.View != nil {
			t.Fatalf("unexpected open_phone_settings ActionResult: %+v", res)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON("ActionResult", raw); err != nil {
			t.Fatalf("ActionResult schema validation failed: %v\n%s", err, string(raw))
		}
	})

	t.Run("ViewerDeviceIDAutoLabeling", func(t *testing.T) {
		devA := sampleDevice("dev_0123456789ab", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
		devB := sampleDevice("dev_fedcba987654", "ExamplePhone Beta", "EX-BETA1", false, true)
		devB.CredentialID = "dev_cred98765432"

		findRow := func(t *testing.T, v *wire.View, key string) wire.Component {
			t.Helper()
			for _, sec := range v.Sections {
				for _, item := range sec.Items {
					if item.Key == key {
						return item
					}
				}
			}
			t.Fatalf("row %q not found in view", key)
			return wire.Component{}
		}

		// Verify UIParams schema accepts optional viewer_device_id and omits it when empty.
		withViewer := wire.UIParams{
			Contribution:   pageUI,
			State:          "",
			Placement:      "extension_page",
			Size:           "full",
			UIVersion:      6,
			Platform:       "android",
			Locale:         "zh-Hans",
			ViewerDeviceID: "dev_0123456789ab",
		}
		rawParams, err := json.Marshal(withViewer)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON("UIParams", rawParams); err != nil {
			t.Fatalf("UIParams with viewer_device_id failed schema validation: %v\n%s", err, string(rawParams))
		}

		cases := []struct {
			name            string
			locale          string
			viewerDeviceID  wire.ViewerDeviceID
			wantRowATitle   string
			wantRowBTitle   string
			wantHeaderTitle string
		}{
			{
				name:            "matched_first_zh",
				locale:          "zh-Hans",
				viewerDeviceID:  "dev_0123456789ab",
				wantRowATitle:   "ExamplePhone Alpha · 本机 · 主手机",
				wantRowBTitle:   "ExamplePhone Beta",
				wantHeaderTitle: "ExamplePhone Alpha (本机)",
			},
			{
				name:            "matched_secondary_zh",
				locale:          "zh-Hans",
				viewerDeviceID:  "dev_fedcba987654",
				wantRowATitle:   "ExamplePhone Alpha · 主手机",
				wantRowBTitle:   "ExamplePhone Beta · 本机",
				wantHeaderTitle: "ExamplePhone Alpha",
			},
			{
				name:            "matched_by_credential_id_en",
				locale:          "en",
				viewerDeviceID:  "dev_cred98765432",
				wantRowATitle:   "ExamplePhone Alpha · Primary",
				wantRowBTitle:   "ExamplePhone Beta · This phone",
				wantHeaderTitle: "ExamplePhone Alpha",
			},
			{
				name:            "matched_first_en",
				locale:          "en",
				viewerDeviceID:  "dev_0123456789ab",
				wantRowATitle:   "ExamplePhone Alpha · This phone · Primary",
				wantRowBTitle:   "ExamplePhone Beta",
				wantHeaderTitle: "ExamplePhone Alpha (This phone)",
			},
			{
				name:            "unmatched_viewer_id_zh",
				locale:          "zh-Hans",
				viewerDeviceID:  "dev_999999999999",
				wantRowATitle:   "ExamplePhone Alpha · 主手机",
				wantRowBTitle:   "ExamplePhone Beta",
				wantHeaderTitle: "ExamplePhone Alpha",
			},
			{
				name:            "absent_viewer_id_backward_compat_zh",
				locale:          "zh-Hans",
				viewerDeviceID:  "",
				wantRowATitle:   "ExamplePhone Alpha · 主手机",
				wantRowBTitle:   "ExamplePhone Beta",
				wantHeaderTitle: "ExamplePhone Alpha",
			},
			{
				name:            "absent_viewer_id_backward_compat_en",
				locale:          "en",
				viewerDeviceID:  "",
				wantRowATitle:   "ExamplePhone Alpha · Primary",
				wantRowBTitle:   "ExamplePhone Beta",
				wantHeaderTitle: "ExamplePhone Alpha",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				hub := newFakeDeviceRelayHub(devA, devB)
				a := newApp()
				if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", nil), hub); err != nil {
					t.Fatal(err)
				}
				v, err := a.render(context.Background(), &ext.UIRequest{
					UIParams: wire.UIParams{
						Contribution:   pageUI,
						Placement:      "extension_page",
						Platform:       "android",
						Locale:         tc.locale,
						UIVersion:      6,
						ViewerDeviceID: tc.viewerDeviceID,
					},
				})
				if err != nil {
					t.Fatalf("render failed: %v", err)
				}
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckViewJSON(raw); err != nil {
					t.Fatalf("CheckViewJSON failed: %v\n%s", err, string(raw))
				}
				if got := findRow(t, v, "dev-"+string(devA.DeviceID)).Title; got != tc.wantRowATitle {
					t.Fatalf("row A title = %q, want %q", got, tc.wantRowATitle)
				}
				if got := findRow(t, v, "dev-"+string(devB.DeviceID)).Title; got != tc.wantRowBTitle {
					t.Fatalf("row B title = %q, want %q", got, tc.wantRowBTitle)
				}
				if got := findRow(t, v, "conn-status").Title; got != tc.wantHeaderTitle {
					t.Fatalf("conn-status title = %q, want %q", got, tc.wantHeaderTitle)
				}
			})
		}

		// Selecting the viewer's own secondary phone via ui.action preserves the 本机 label in conn-status.
		hub := newFakeDeviceRelayHub(devA, devB)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", nil), hub); err != nil {
			t.Fatal(err)
		}
		actRes, err := a.action(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Contribution:   pageUI,
				Placement:      "extension_page",
				Platform:       "android",
				Locale:         "zh-Hans",
				UIVersion:      6,
				ViewerDeviceID: "dev_fedcba987654",
				Action:         "device:dev_fedcba987654",
			},
		})
		if err != nil || actRes.View == nil {
			t.Fatalf("device select action failed: res=%+v err=%v", actRes, err)
		}
		if got := findRow(t, actRes.View, "conn-status").Title; got != "ExamplePhone Beta (本机)" {
			t.Fatalf("selected viewer phone header = %q, want %q", got, "ExamplePhone Beta (本机)")
		}
	})

	t.Run("ActionResultSchemaValidationAndTaskDetail", func(t *testing.T) {
		hub := newFakeDeviceRelayHub(dev1, dev2)
		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatal(err)
		}
		for _, act := range []string{"refresh", "device:dev_demo_2", "test:dev_demo_2", "set_default:dev_demo_2"} {
			res, err := a.action(context.Background(), &ext.UIRequest{
				UIParams: wire.UIParams{
					Contribution: pageUI,
					Placement:    "extension_page",
					Platform:     "android",
					Locale:       "zh-Hans",
					UIVersion:    6,
					Action:       act,
				},
			})
			if err != nil {
				t.Fatalf("action(%s) failed: %v", act, err)
			}
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.ValidateJSON("ActionResult", raw); err != nil {
				t.Fatalf("action(%s) failed ValidateJSON(ActionResult): %v\n%s", act, err, string(raw))
			}
			if res.View != nil {
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("action(%s) returned invalid view: %v", act, err)
				}
			}
		}

		// Task detail view (missing + found) & empty / permission-denied views across locales
		missingDetail, err := a.action(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Contribution: pageUI,
				Placement:    "extension_page",
				Platform:     "android",
				Locale:       "zh-Hans",
				UIVersion:    6,
				Action:       "detail:dev_demo_2:hp_nonexistent",
			},
		})
		if err != nil || missingDetail.View == nil {
			t.Fatalf("missing task detail action failed: res=%+v err=%v", missingDetail, err)
		}
		if raw, _ := json.Marshal(missingDetail.View); wire.CheckViewJSON(raw) != nil {
			t.Fatalf("missing detail view failed CheckViewJSON: %v", wire.CheckViewJSON(raw))
		}

		for _, loc := range []string{"zh-Hans", "en"} {
			emptyHub := newFakeDeviceRelayHub()
			ae := newApp()
			if _, err := ae.initWithHub(context.Background(), testInitPayload(t, "", nil), emptyHub); err != nil {
				t.Fatal(err)
			}
			vEmpty, err := ae.render(context.Background(), &ext.UIRequest{
				UIParams: wire.UIParams{Contribution: pageUI, Placement: "extension_page", Platform: "android", Locale: loc, UIVersion: 6},
			})
			if err != nil {
				t.Fatalf("empty render(%s): %v", loc, err)
			}
			rawEmpty, _ := json.Marshal(vEmpty)
			if err := wire.CheckViewJSON(rawEmpty); err != nil {
				t.Fatalf("empty view(%s) failed CheckViewJSON: %v", loc, err)
			}
		}
	})
}

// TestApprovalWindowGuidanceAndWriteTimeoutProtection verifies:
//   - All 4 write actions' actions.describe output includes the approval-window & anti-duplicate notice
//     and validates against ConnectorDescribeResult schema
//   - actions.do and tools.call do not spawn orphan tasks when ctx is already cancelled/expired, and
//     return a clear diagnostic error directing the caller to check personaphone_list_tasks
//   - connector.status validates against ConnectorStatus schema and emits helpful guide lines when not ok
func TestApprovalWindowGuidanceAndWriteTimeoutProtection(t *testing.T) {
	dev := sampleDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1", true, true)
	hub := newFakeDeviceRelayHub(dev)
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, "", map[string]any{"require_confirmation": true}), hub); err != nil {
		t.Fatal(err)
	}

	describeCases := []struct {
		name string
		args map[string]any
	}{
		{"personaphone_run_task", map[string]any{"goal": "打开天气查看温度", "request_id": "11111111-2222-4333-8444-555555555555"}},
		{"personaphone_answer", map[string]any{"task_id": "hp_test1", "text": "继续"}},
		{"personaphone_steer_task", map[string]any{"task_id": "hp_test1", "text": "只看今天"}},
		{"personaphone_cancel_task", map[string]any{"task_id": "hp_test1"}},
	}
	for _, tc := range describeCases {
		res, err := a.connector(context.Background(), "actions.describe", mustJSON(map[string]any{
			"contribution": connectorID,
			"name":         tc.name,
			"args":         tc.args,
		}))
		if err != nil {
			t.Fatalf("actions.describe(%s) failed: %v", tc.name, err)
		}
		b, _ := json.Marshal(res)
		if err := wire.ValidateJSON("ConnectorDescribeResult", b); err != nil {
			t.Fatalf("actions.describe(%s) failed ConnectorDescribeResult schema: %v\n%s", tc.name, err, string(b))
		}
		if !strings.Contains(string(b), "15-min") || !strings.Contains(string(b), "personaphone_list_tasks") {
			t.Fatalf("actions.describe(%s) missing approval-window / anti-duplicate notice:\n%s", tc.name, string(b))
		}
	}

	// Pre-cancelled context on actions.do must NOT spawn a task and must return explicit guidance
	expiredCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, doErr := a.connector(expiredCtx, "actions.do", mustJSON(map[string]any{
		"contribution": connectorID,
		"request_id":   "req-cancelled-1",
		"name":         "personaphone_run_task",
		"args":         map[string]any{"goal": "不应在已取消上下文启动"},
	}))
	if doErr == nil {
		t.Fatal("expected error when actions.do receives cancelled context")
	}
	if !errors.Is(doErr, context.Canceled) || !strings.Contains(doErr.Error(), "personaphone_list_tasks") {
		t.Fatalf("expected wrapped context.Canceled with personaphone_list_tasks guidance, got: %v", doErr)
	}
	if listed := a.snapshot().runner.listForDevice("", 10, ""); len(listed.Tasks) != 0 {
		t.Fatalf("cancelled actions.do must not spawn an orphan task, got %d task(s)", len(listed.Tasks))
	}

	// connector.status schema validation for empty / permission_denied / ok states
	emptyHub := newFakeDeviceRelayHub()
	aEmpty := newApp()
	if _, err := aEmpty.initWithHub(context.Background(), testInitPayload(t, "", nil), emptyHub); err != nil {
		t.Fatal(err)
	}
	emptySt := aEmpty.status(context.Background())
	stRaw, _ := json.Marshal(emptySt)
	if err := wire.ValidateJSON("ConnectorStatus", stRaw); err != nil {
		t.Fatalf("empty connector.status failed schema: %v\n%s", err, string(stRaw))
	}
	if emptySt["state"] != wire.ConnectorStateOk {
		t.Fatalf("empty connector.status must stay ok to keep diagnostic/history tools unblocked, got: %s", string(stRaw))
	}
	if !strings.Contains(string(stRaw), "暂无在线手机") || !strings.Contains(string(stRaw), "设置 › 连接器 › 这台手机") || !strings.Contains(string(stRaw), "设置 › 扩展 › Persona 手机操控") {
		t.Fatalf("empty connector.status missing truthful offline summary or entry pointers:\n%s", string(stRaw))
	}

	emptyHub.mu.Lock()
	emptyHub.devicesErr = &ext.Error{Code: relayErrorPermissionDenied, Message: "missing device.relay:phone_control"}
	emptyHub.mu.Unlock()
	aEmpty.invalidateDeviceCache()
	permSt := aEmpty.status(context.Background())
	permRaw, _ := json.Marshal(permSt)
	if err := wire.ValidateJSON("ConnectorStatus", permRaw); err != nil {
		t.Fatalf("no_permission connector.status failed schema: %v\n%s", err, string(permRaw))
	}
	if permSt["state"] != wire.ConnectorStateNoPermission {
		t.Fatalf("no_permission connector.status must stay blocked with no_permission, got: %s", string(permRaw))
	}
	if !strings.Contains(string(permRaw), "device.relay:phone_control") {
		t.Fatalf("no_permission connector.status guide missing permission hint:\n%s", string(permRaw))
	}
}
