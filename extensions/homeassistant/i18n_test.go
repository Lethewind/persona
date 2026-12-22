package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertNoHanJSON(t *testing.T, label string, v any, allowedUserStrings ...string) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: marshal: %v", label, err)
	}
	cleaned := string(raw)
	sortedAllowed := slices.Clone(allowedUserStrings)
	slices.SortFunc(sortedAllowed, func(a, b string) int { return len(b) - len(a) })
	for _, u := range sortedAllowed {
		if u != "" {
			cleaned = strings.ReplaceAll(cleaned, u, "")
		}
	}
	if hasHan(cleaned) {
		var bad []string
		for _, field := range strings.FieldsFunc(cleaned, func(r rune) bool { return r == '"' || r == ',' || r == '{' || r == '}' }) {
			if hasHan(field) {
				bad = append(bad, field)
			}
		}
		t.Errorf("%s contains unexpected Han characters: %v\nfull=%s", label, bad, string(raw))
	}
	return string(raw)
}

func reqLocale(ver int, locale string, st any, action string, values map[string]string) *ext.UIRequest {
	r := reqV(ver, st, action, values)
	r.Locale = locale
	return r
}

func renderLocale(t *testing.T, a *app, ver int, locale string, st any) *wire.View {
	t.Helper()
	v, err := a.render(context.Background(), reqLocale(ver, locale, st, "", nil))
	if err != nil {
		t.Fatalf("render(v=%d, locale=%q): %v", ver, locale, err)
	}
	check(t, v)
	return v
}

func actLocale(t *testing.T, a *app, ver int, locale string, st pageState, action string, values map[string]string) (*wire.ActionResult, pageState) {
	t.Helper()
	res, err := a.action(context.Background(), reqLocale(ver, locale, st, action, values))
	if err != nil {
		t.Fatalf("action(%q, locale=%q): %v", action, locale, err)
	}
	if res.View != nil {
		check(t, res.View)
		var next pageState
		_ = json.Unmarshal([]byte(res.View.State), &next)
		return res, next
	}
	return res, st
}

// englishRichHA builds a purely synthetic English Home Assistant server covering every UI surface:
// overview, rooms, devices, dials, alerts, weather, offline devices, IR remotes, shortcuts,
// logbook, automations, scripts, scenes, entity settings, attributes, and history.
func englishRichHA(t *testing.T) (*richHA, map[string]map[string]any) {
	t.Helper()
	r := newRichHA(t)
	scripts := map[string]map[string]any{
		"persona_65000001abcd": {
			"alias":       "Movie Night",
			"description": "shortcut",
			"icon":        "mdi:television",
			"mode":        "single",
			"sequence": []any{
				map[string]any{"action": "light.turn_off", "target": map[string]any{"entity_id": []any{"light.lounge_main"}}, "continue_on_error": true},
				map[string]any{"action": "button.press", "target": map[string]any{"entity_id": "button.tv_power_on"}, "continue_on_error": true},
			},
		},
		"persona_65000002ef01": {
			"alias": "Edited Script",
			"mode":  "single",
			"sequence": []any{
				map[string]any{"action": "notify.mobile_app", "data": map[string]any{"message": "hi"}},
			},
		},
	}

	now := time.Now().UTC().Truncate(time.Minute)
	at := now.Add(-20 * time.Minute)
	r.mu.Lock()
	r.state = map[string]State{}
	for _, s := range []State{
		{EntityID: "light.lounge_main", State: "on", Attributes: map[string]any{"friendly_name": "Lounge Ceiling Light", "brightness": 180.0, "supported_color_modes": []any{"brightness"}, "color_temp": 320.0}},
		{EntityID: "switch.lounge_aux", State: "off", Attributes: map[string]any{"friendly_name": "Lounge Ceiling Light Aux"}},
		{EntityID: "switch.lounge_cfg", State: "on", Attributes: map[string]any{"friendly_name": "Lounge Ceiling Light Default Power"}},
		{EntityID: "sensor.lounge_diag", State: "-45", Attributes: map[string]any{"friendly_name": "Lounge Signal", "unit_of_measurement": "dBm"}},
		{EntityID: "climate.lounge_ac", State: "cool", Attributes: map[string]any{"friendly_name": "Lounge AC", "temperature": 24.0, "current_temperature": 26.5, "target_temp_step": 1.0, "min_temp": 16.0, "max_temp": 30.0, "hvac_modes": []any{"off", "cool", "heat", "auto"}, "supported_features": 385.0}},
		{EntityID: "fan.lounge_fan", State: "on", Attributes: map[string]any{"friendly_name": "Desk Fan", "percentage": 60.0, "percentage_step": 20.0, "supported_features": 1.0}},
		{EntityID: "cover.bedroom_curtain", State: "open", Attributes: map[string]any{"friendly_name": "Bedroom Curtain", "device_class": "curtain", "current_position": 45.0, "supported_features": 15.0}},
		{EntityID: "light.bedroom_lamp", State: "off", Attributes: map[string]any{"friendly_name": "Bedside Lamp", "supported_color_modes": []any{"onoff"}}},
		{EntityID: "switch.bedroom_plug", State: "unavailable", Attributes: map[string]any{"friendly_name": "Desk Plug"}},
		{EntityID: "switch.hall_plug", State: "unavailable", Attributes: map[string]any{"friendly_name": "Hall Plug"}},
		{EntityID: "lock.front_door", State: "unlocked", Attributes: map[string]any{"friendly_name": "Front Door Lock"}},
		{EntityID: "alarm_control_panel.home_alarm", State: "disarmed", Attributes: map[string]any{"friendly_name": "Home Alarm"}},
		{EntityID: "binary_sensor.kitchen_leak", State: "on", Attributes: map[string]any{"friendly_name": "Kitchen Leak", "device_class": "moisture"}},
		{EntityID: "binary_sensor.front_contact", State: "on", Attributes: map[string]any{"friendly_name": "Front Door Sensor", "device_class": "door"}},
		{EntityID: "sensor.door_battery", State: "12", Attributes: map[string]any{"friendly_name": "Door Battery", "device_class": "battery", "unit_of_measurement": "%"}},
		{EntityID: "sensor.lounge_temp", State: "26.5", Attributes: map[string]any{"friendly_name": "Lounge Temperature", "device_class": "temperature", "unit_of_measurement": "°C"}},
		{EntityID: "sensor.lounge_humid", State: "48", Attributes: map[string]any{"friendly_name": "Lounge Humidity", "device_class": "humidity", "unit_of_measurement": "%"}},
		{EntityID: "sensor.bedroom_temp", State: "23.0", Attributes: map[string]any{"friendly_name": "Bedroom Temperature", "device_class": "temperature", "unit_of_measurement": "°C"}},
		{EntityID: "weather.outside", State: "partlycloudy", Attributes: map[string]any{"friendly_name": "Local Weather", "temperature": 19.5, "humidity": 55.0, "temperature_unit": "°C"}},
		{EntityID: "media_player.lounge_speaker", State: "playing", Attributes: map[string]any{"friendly_name": "Lounge Speaker", "media_title": "Jazz FM", "volume_level": 0.4, "supported_features": 384.0}},
		{EntityID: "select.fan_mode", State: "Normal", Attributes: map[string]any{"friendly_name": "Fan Mode", "options": []any{"Normal", "Quiet"}}},
		{EntityID: "number.dim_limit", State: "80", Attributes: map[string]any{"friendly_name": "Dim Limit", "min": 10.0, "max": 100.0, "step": 5.0}},
		{EntityID: "button.tv_power_on", State: at.Format(time.RFC3339Nano), Attributes: map[string]any{"friendly_name": "Lounge TV Power On"}},
		{EntityID: "button.tv_power_off", State: at.Add(-10 * time.Minute).Format(time.RFC3339Nano), Attributes: map[string]any{"friendly_name": "Lounge TV Power Off"}},
		{EntityID: "button.tv_vol_up", State: "unknown", Attributes: map[string]any{"friendly_name": "Lounge TV Volume Up"}},
		{EntityID: "automation.evening_lights", State: "on", Attributes: map[string]any{"friendly_name": "Evening Lights", "id": "auto_1", "last_triggered": at.Format(time.RFC3339Nano)}},
		{EntityID: "automation.away_mode", State: "off", Attributes: map[string]any{"friendly_name": "Away Mode", "id": "auto_2"}},
		{EntityID: "script.good_morning", State: "off", Attributes: map[string]any{"friendly_name": "Good Morning", "last_triggered": at.Format(time.RFC3339Nano)}},
		{EntityID: "script.persona_65000001abcd", State: "off", Attributes: map[string]any{"friendly_name": "Movie Night"}},
		{EntityID: "scene.relax", State: at.Format(time.RFC3339Nano), Attributes: map[string]any{"friendly_name": "Relax"}},
		{EntityID: "camera.porch_cam", State: "idle", Attributes: map[string]any{"friendly_name": "Porch Camera"}},
		{EntityID: "shell_command.restart", State: "unknown", Attributes: map[string]any{"friendly_name": "Restart Command"}},
	} {
		s.LastChanged, s.LastUpdated = at, at
		r.state[s.EntityID] = s
	}
	r.areas = areasJSON([][3]any{
		{"lounge", "Living Room", []string{"light.lounge_main", "switch.lounge_aux", "switch.lounge_cfg", "sensor.lounge_diag", "climate.lounge_ac", "fan.lounge_fan", "sensor.lounge_temp", "sensor.lounge_humid", "media_player.lounge_speaker", "button.tv_power_on", "button.tv_power_off", "button.tv_vol_up"}},
		{"bedroom", "Bedroom", []string{"cover.bedroom_curtain", "light.bedroom_lamp", "switch.bedroom_plug", "sensor.bedroom_temp", "select.fan_mode", "number.dim_limit"}},
		{"kitchen", "Kitchen", []string{"binary_sensor.kitchen_leak", "switch.hall_plug", "lock.front_door", "binary_sensor.front_contact", "sensor.door_battery"}},
		{"study", "Study", []string{"alarm_control_panel.home_alarm", "camera.porch_cam"}},
	})
	r.ws.entities = []map[string]any{
		{"entity_id": "light.lounge_main", "device_id": "dev_lounge_light"},
		{"entity_id": "switch.lounge_aux", "device_id": "dev_lounge_light"},
		{"entity_id": "switch.lounge_cfg", "device_id": "dev_lounge_light", "entity_category": "config"},
		{"entity_id": "sensor.lounge_diag", "device_id": "dev_lounge_light", "entity_category": "diagnostic"},
		{"entity_id": "button.tv_power_on", "device_id": "dev_tv_ir"},
		{"entity_id": "button.tv_power_off", "device_id": "dev_tv_ir"},
		{"entity_id": "button.tv_vol_up", "device_id": "dev_tv_ir"},
	}
	r.ws.devices = []map[string]any{
		{"id": "dev_lounge_light", "name": "Lounge Ceiling Light"},
		{"id": "dev_tv_ir", "name": "Lounge TV"},
	}
	logRaw, _ := json.Marshal([]LogEntry{
		{When: flexTime{now.Add(-90 * time.Minute)}, EntityID: "light.lounge_main", State: "on", ContextEntity: "automation.evening_lights", ContextName: "Evening Lights"},
		{When: flexTime{now.Add(-80 * time.Minute)}, EntityID: "automation.evening_lights", Message: "has been triggered by time"},
		{When: flexTime{now.Add(-70 * time.Minute)}, EntityID: "script.good_morning", Message: "started"},
		{When: flexTime{now.Add(-69 * time.Minute)}, EntityID: "script.good_morning", Message: "finished"},
		{When: flexTime{now.Add(-60 * time.Minute)}, EntityID: "scene.relax", State: now.Add(-60 * time.Minute).Format(time.RFC3339Nano), ContextUser: "u1", ContextDomain: "scene", ContextSvc: "turn_on"},
		{When: flexTime{now.Add(-50 * time.Minute)}, EntityID: "light.bedroom_lamp", State: "off", ContextUser: "u1"},
		// Noisy entity (> logPageNoisy)
		{When: flexTime{now.Add(-40 * time.Minute)}, EntityID: "fan.lounge_fan", State: "on"},
		{When: flexTime{now.Add(-35 * time.Minute)}, EntityID: "fan.lounge_fan", State: "off"},
		{When: flexTime{now.Add(-30 * time.Minute)}, EntityID: "fan.lounge_fan", State: "on"},
		{When: flexTime{now.Add(-25 * time.Minute)}, EntityID: "fan.lounge_fan", State: "off"},
	})
	r.logbook = string(logRaw)
	r.services = `[{"domain":"light","services":{"turn_on":{},"turn_off":{}}},{"domain":"switch","services":{"turn_on":{},"turn_off":{}}},` +
		`{"domain":"fan","services":{"turn_on":{},"turn_off":{},"set_percentage":{}}},{"domain":"cover","services":{"open_cover":{},"close_cover":{},"stop_cover":{},"set_cover_position":{}}},` +
		`{"domain":"climate","services":{"turn_on":{},"turn_off":{},"set_temperature":{},"set_hvac_mode":{}}},{"domain":"media_player","services":{"turn_on":{},"turn_off":{},"media_play_pause":{},"volume_up":{},"volume_down":{}}},` +
		`{"domain":"lock","services":{"lock":{},"unlock":{}}},{"domain":"alarm_control_panel","services":{"alarm_arm_home":{},"alarm_arm_away":{},"alarm_disarm":{}}},` +
		`{"domain":"button","services":{"press":{}}},{"domain":"select","services":{"select_option":{}}},{"domain":"number","services":{"set_value":{}}},` +
		`{"domain":"automation","services":{"trigger":{},"turn_on":{},"turn_off":{}}},{"domain":"script","services":{"turn_on":{},"turn_off":{}}},{"domain":"scene","services":{"turn_on":{}}}]`
	r.mu.Unlock()

	baseServe := r.serve
	r.more = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.HasPrefix(req.URL.Path, "/api/config/script/config/") {
			if !r.authed(req) {
				w.WriteHeader(http.StatusUnauthorized)
				return true
			}
			key := strings.TrimPrefix(req.URL.Path, "/api/config/script/config/")
			switch req.Method {
			case http.MethodGet:
				cfg, ok := scripts[key]
				if !ok {
					http.NotFound(w, req)
					return true
				}
				_ = json.NewEncoder(w).Encode(cfg)
				return true
			case http.MethodPost:
				var cfg map[string]any
				_ = json.NewDecoder(req.Body).Decode(&cfg)
				scripts[key] = cfg
				r.put(State{EntityID: "script." + key, State: "off", Attributes: map[string]any{"friendly_name": cfg["alias"]}})
				fmt.Fprint(w, `{"result":"ok"}`)
				return true
			case http.MethodDelete:
				delete(scripts, key)
				r.mu.Lock()
				delete(r.state, "script."+key)
				r.mu.Unlock()
				fmt.Fprint(w, `{"result":"ok"}`)
				return true
			}
		}
		return baseServe(w, req)
	}
	return r, scripts
}

func TestEnglishViewsHaveNoHan(t *testing.T) {
	r, _ := englishRichHA(t)
	a := richApp(t, r, Config{})
	a.dataDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(a.dataDir, homeUSDZFile), syntheticHomeUSDZ(t, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	fixJSON := `{
		"wall_height": 1.1,
		"devices": [
			{"entity": "light.lounge_main", "at": [1.5, 1.5], "height": 2.4},
			{"entity": "climate.lounge_ac", "at": [2.5, 1.5], "height": 2.2},
			{"entity": "button.tv_power_on", "at": [3.0, 2.0], "height": 1.2}
		]
	}`
	if err := os.WriteFile(filepath.Join(a.dataDir, sceneFixFile), []byte(fixJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Overview across UI versions (including 3D scene on v11, poster on v6, list on v4 & v1)
	for _, ver := range []int{11, 6, 4, 1} {
		v := renderLocale(t, a, ver, "en-US", nil)
		got := assertNoHanJSON(t, fmt.Sprintf("overview v%d", ver), v)
		if ver == 11 {
			if !strings.Contains(got, `"3D view of home`) || !strings.Contains(got, `"1 light on"`) {
				t.Errorf("overview v11 missing English 3D scene text: %s", got)
			}
		}
		if ver >= 6 {
			for _, want := range []string{`"Attention`, `"Controls`, `"Areas`, `"All off"`, `"New"`, `"Refresh"`} {
				if !strings.Contains(got, want) {
					t.Errorf("overview v%d missing %s", ver, want)
				}
			}
		}
	}

	// Overview with offline unfolded & all devices expanded
	vLost := renderLocale(t, a, 6, "en-US", pageState{Lost: true, All: true, Rooms: true})
	assertNoHanJSON(t, "overview expanded", vLost)

	// 2. Room pages: devices, sensors, all, offline shown, older UI versions
	for _, st := range []pageState{
		{Area: "lounge", Kind: "devices"},
		{Area: "lounge", Kind: "sensors"},
		{Area: "lounge", Kind: "all"},
		{Area: "bedroom", Kind: "devices", Offline: true},
		{Area: "bedroom", Kind: "sensors"},
	} {
		v := renderLocale(t, a, 6, "en-US", st)
		assertNoHanJSON(t, fmt.Sprintf("room v6 %+v", st), v)
	}
	assertNoHanJSON(t, "room v3", renderLocale(t, a, 3, "en-US", pageState{Area: "lounge", Kind: "devices"}))
	assertNoHanJSON(t, "room v1", renderLocale(t, a, 1, "en-US", pageState{Area: "lounge", Kind: "devices", Pick: true}))

	// 3. Device detail pages across entity types (including unfolded device settings & attributes)
	for _, st := range []pageState{
		{Entity: "light.lounge_main"},
		{Entity: "light.lounge_main", Sub: true, Attrs: true},
		{Entity: "climate.lounge_ac"},
		{Entity: "lock.front_door"},
		{Entity: "alarm_control_panel.home_alarm"},
		{Entity: "select.fan_mode"},
		{Entity: "number.dim_limit"},
		{Entity: "switch.bedroom_plug"},
		{Entity: "camera.porch_cam"},
		{Entity: "shell_command.restart"},
		{Entity: "light.does_not_exist"},
	} {
		v := renderLocale(t, a, 6, "en-US", st)
		assertNoHanJSON(t, fmt.Sprintf("entity v6 %+v", st), v)
	}
	assertNoHanJSON(t, "entity v2", renderLocale(t, a, 2, "en-US", pageState{Entity: "light.lounge_main", Attrs: true}))

	// 4. Activity (logbook) page: devices & all, v6 & v1, plus empty state
	vLogDev := renderLocale(t, a, 6, "en-US", pageState{Tab: "log"})
	gotLog := assertNoHanJSON(t, "log devices v6", vLogDev)
	if !strings.Contains(gotLog, `"Activity"`) || !strings.Contains(gotLog, `"Today`) {
		t.Errorf("log page missing English labels: %s", gotLog)
	}
	assertNoHanJSON(t, "log all v6", renderLocale(t, a, 6, "en-US", pageState{Tab: "log", LogAll: true}))
	assertNoHanJSON(t, "log v1", renderLocale(t, a, 1, "en-US", pageState{Tab: "log"}))

	// 5. Automations page (automations, scripts, scenes)
	vAuto := renderLocale(t, a, 6, "en-US", pageState{Tab: "auto"})
	gotAuto := assertNoHanJSON(t, "auto v6", vAuto)
	for _, want := range []string{`"Automations · 2"`, `"Scripts · 2"`, `"Scenes · 1"`, `"Enabled"`, `"Disabled"`} {
		if !strings.Contains(gotAuto, want) {
			t.Errorf("auto page missing %s", want)
		}
	}

	// 6. Search page (matches, no matches, UIVersion 1)
	assertNoHanJSON(t, "search matches", renderLocale(t, a, 6, "en-US", pageState{Q: "Lounge"}))
	assertNoHanJSON(t, "search empty", renderLocale(t, a, 6, "en-US", pageState{Q: "nonexistent"}))
	assertNoHanJSON(t, "search v1", renderLocale(t, a, 1, "en-US", pageState{Q: "Lounge"}))

	// 7. Shortcut form: new, edit, modified-in-HA, validation error, save, run, delete
	assertNoHanJSON(t, "shortcut new", renderLocale(t, a, 6, "en-US", pageState{SC: "persona_65000099cafe"}))
	assertNoHanJSON(t, "shortcut edit", renderLocale(t, a, 6, "en-US", pageState{SC: "persona_65000001abcd"}))
	assertNoHanJSON(t, "shortcut modified", renderLocale(t, a, 6, "en-US", pageState{SC: "persona_65000002ef01"}))

	resBadSave, _ := actLocale(t, a, 6, "en-US", pageState{SC: "persona_65000099cafe"}, "sc:save", map[string]string{"name": ""})
	assertNoHanJSON(t, "shortcut save empty name", resBadSave)
	resRunSC, _ := actLocale(t, a, 6, "en-US", pageState{}, "sc:run", map[string]string{"sc": "persona_65000001abcd"})
	assertNoHanJSON(t, "shortcut run", resRunSC)

	// 8. Actions & toasts: refresh, switch, slider, stepper, remote power, mark off, all off
	resRefresh, _ := actLocale(t, a, 6, "en-US", pageState{}, "refresh", nil)
	assertNoHanJSON(t, "action refresh", resRefresh)
	if resRefresh.Toast != "Refreshed" {
		t.Errorf("refresh toast = %q, want Refreshed", resRefresh.Toast)
	}

	pwrName, _ := controlOf("power", "light.lounge_main")
	resPwr, _ := actLocale(t, a, 6, "en-US", pageState{}, "ctl:power", map[string]string{"entity": "light.lounge_main", pwrName: "false"})
	assertNoHanJSON(t, "action ctl:power", resPwr)

	resMark, _ := actLocale(t, a, 6, "en-US", pageState{}, "irmark:button.tv_power_on", nil)
	assertNoHanJSON(t, "action irmark", resMark)

	resBtn, _ := actLocale(t, a, 6, "en-US", pageState{}, "do:button.tv_power_on|press", nil)
	assertNoHanJSON(t, "action remote button", resBtn)

	resBadNum, _ := actLocale(t, a, 6, "en-US", pageState{Entity: "number.dim_limit"}, "num", map[string]string{"value": "abc"})
	assertNoHanJSON(t, "action bad number", resBadNum)

	// 9. Non-admin ByType fallback & unconfigured error page
	r.mu.Lock()
	r.user = true
	r.mu.Unlock()
	aNoAdmin := richApp(t, r, Config{})
	vByType := renderLocale(t, aNoAdmin, 6, "en-US", nil)
	gotByType := assertNoHanJSON(t, "non-admin byType", vByType)
	if !strings.Contains(gotByType, `"Types ·`) || !strings.Contains(gotByType, `"All types"`) {
		t.Errorf("non-admin view missing English type labels: %s", gotByType)
	}

	aUnconf := newApp(t.Logf)
	vUnconf := renderLocale(t, aUnconf, 6, "en-US", nil)
	assertNoHanJSON(t, "unconfigured error", vUnconf)
}

func TestLocaleSelectionAndFallback(t *testing.T) {
	for _, tc := range []struct {
		locale string
		wantZH bool
	}{
		{"", true},
		{"   ", true},
		{"zh", true},
		{"zh-Hans", true},
		{"zh-CN", true},
		{"zh_CN", true},
		{"ZH-HANS-CN", true},
		{"en", false},
		{"en-US", false},
		{"en_GB", false},
		{"fr-FR", false},
		{"de", false},
		{"ja-JP", false},
	} {
		got := textsFor(tc.locale)
		if got.isZH != tc.wantZH {
			t.Errorf("textsFor(%q).isZH = %v, want %v", tc.locale, got.isZH, tc.wantZH)
		}
	}

	r, _ := englishRichHA(t)
	a := richApp(t, r, Config{})

	// Empty locale keeps Chinese
	vEmpty := renderLocale(t, a, 6, "", nil)
	if vEmpty.Title != "家" {
		t.Errorf("empty locale Title = %q, want 家", vEmpty.Title)
	}

	// Unsupported locale (fr-FR) falls back to English with zero Han
	vFrench := renderLocale(t, a, 6, "fr-FR", nil)
	assertNoHanJSON(t, "fr-FR fallback", vFrench)
	if vFrench.Title != "Home" {
		t.Errorf("fr-FR Title = %q, want Home", vFrench.Title)
	}
}

func TestEnglishPreservesUserChineseNames(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})
	v := renderLocale(t, a, 6, "en-US", nil)

	// All synthetic Chinese user-defined names from newFakeHA must remain verbatim.
	userNames := []string{
		"客厅", "卧室", "厨房",
		"客厅灯", "卧室灯", "风扇插座", "客厅空调", "空调",
		"客厅温度", "冷冻室温度", "入户门锁", "空调风模式", "厨房漏水", "漏水",
		"标准", "静音",
	}
	raw := assertNoHanJSON(t, "en-US with Chinese user names", v, userNames...)
	for _, keep := range []string{"客厅", "卧室", "厨房", "客厅灯", "卧室灯"} {
		if !strings.Contains(raw, keep) {
			t.Errorf("user-defined Chinese name %q was lost in English view", keep)
		}
	}

	// Chinese-name type & shortcut icon detection must remain intact.
	if icon, _, ok := nameLook("客厅吸顶灯"); !ok || icon != "light" {
		t.Errorf("nameLook Chinese light = (%q, %v), want light", icon, ok)
	}
	if icon, _ := areaLook(&home{}, &Area{Name: "客厅"}); icon != "sofa" {
		t.Errorf("areaLook Chinese living room = %q, want sofa", icon)
	}
	if icon, _, _ := shortcutLook("回家"); icon != "home" {
		t.Errorf("shortcutLook Chinese home = %q, want home", icon)
	}
}

func TestLocaleCacheIsolation(t *testing.T) {
	// 1. 3D scene poster cache must not mix zh and en across alternating renders.
	r, _ := englishRichHA(t)
	a := richApp(t, r, Config{})
	a.dataDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(a.dataDir, homeUSDZFile), syntheticHomeUSDZ(t, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	fixJSON := `{"wall_height": 1.1, "devices": [{"entity": "light.lounge_main", "at": [1.5, 1.5], "height": 2.4}]}`
	if err := os.WriteFile(filepath.Join(a.dataDir, sceneFixFile), []byte(fixJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	vZH := renderLocale(t, a, 11, "zh-Hans", nil)
	vEN := renderLocale(t, a, 11, "en-US", nil)
	vZH2 := renderLocale(t, a, 11, "zh-Hans", nil)

	scZH := vZH.Sections[0].Items[0]
	scEN := vEN.Sections[0].Items[0]
	scZH2 := vZH2.Sections[0].Items[0]

	if scZH.Poster == nil || scEN.Poster == nil {
		t.Fatalf("missing poster refs: zh=%v en=%v", scZH.Poster, scEN.Poster)
	}
	if scZH.Poster.Ref == scEN.Poster.Ref {
		t.Errorf("poster ref collided across locales: %q", scZH.Poster.Ref)
	}
	if scZH.Poster.Ref != scZH2.Poster.Ref {
		t.Errorf("same locale produced different poster refs: %q vs %q", scZH.Poster.Ref, scZH2.Poster.Ref)
	}
	if !strings.Contains(scZH.Alt, "家的三维视图") || !strings.Contains(scEN.Alt, "3D view of home") {
		t.Errorf("unexpected scene alt: zh=%q en=%q", scZH.Alt, scEN.Alt)
	}
	assertNoHanJSON(t, "3D scene en-US", scEN)

	for _, refID := range []string{scZH.Poster.Ref, scEN.Poster.Ref} {
		img, err := a.image(context.Background(), &ext.ImageRequest{UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: refID, Width: 320}})
		if err != nil || img == nil || img.Data == "" {
			t.Errorf("image(%q) failed: %v", refID, err)
		}
	}

	// 2. Cached auth error (authPause / h.lastErr) must render in each caller's locale without leaking.
	bad := newApp(t.Logf)
	bad.configure(Config{URL: r.srv.URL}, "wrong-token")
	vErrZH := renderLocale(t, bad, 6, "zh-Hans", nil)
	vErrEN := renderLocale(t, bad, 6, "en-US", nil)
	if !strings.Contains(texts(vErrZH), "401") || !hasHan(texts(vErrZH)) {
		t.Errorf("expected Chinese auth error for zh-Hans: %s", texts(vErrZH))
	}
	assertNoHanJSON(t, "cached auth error en-US", vErrEN)
	if !strings.Contains(texts(vErrEN), "401") {
		t.Errorf("expected English 401 auth error for en-US: %s", texts(vErrEN))
	}

	// 3. Cached states with non-admin ByType fallback must not contaminate across locales.
	r.mu.Lock()
	r.user = true
	r.mu.Unlock()
	aByType := richApp(t, r, Config{})
	vBTZH := renderLocale(t, aByType, 6, "zh-Hans", nil)
	vBTEN := renderLocale(t, aByType, 6, "en-US", nil)
	if !strings.Contains(texts(vBTZH), "类型 ·") {
		t.Errorf("expected Chinese ByType view: %s", texts(vBTZH))
	}
	assertNoHanJSON(t, "cached ByType en-US", vBTEN)
}

func TestAssistantToolsRemainChinese(t *testing.T) {
	r, _ := englishRichHA(t)
	a := richApp(t, r, Config{})
	// Render in English first to confirm UI locale never affects assistant tools.
	_ = renderLocale(t, a, 6, "en-US", nil)

	overview := callT(t, a, id+"_overview", map[string]any{})
	if !strings.Contains(overview, "个设备") || !strings.Contains(overview, "开着") {
		t.Errorf("tool overview should remain Chinese: %s", overview)
	}
	search := callT(t, a, id+"_search", map[string]any{"query": "Lounge"})
	if !strings.Contains(search, "找到") {
		t.Errorf("tool search should remain Chinese: %s", search)
	}
	entity := callT(t, a, id+"_entity", map[string]any{"entity_id": "light.lounge_main"})
	if !strings.Contains(entity, "状态：开") || !strings.Contains(entity, "区域：") {
		t.Errorf("tool entity should remain Chinese: %s", entity)
	}
	autos := callT(t, a, id+"_automations", map[string]any{})
	if !strings.Contains(autos, "## 自动化") || !strings.Contains(autos, "开着") {
		t.Errorf("tool automations should remain Chinese: %s", autos)
	}
	logbook := callT(t, a, id+"_logbook", map[string]any{"hours": 2})
	if !strings.Contains(logbook, "日志") {
		t.Errorf("tool logbook should remain Chinese: %s", logbook)
	}
	if !slices.Contains([]string{"zh", "en"}, textsFor("en").lang) {
		t.Fatal("unexpected lang")
	}
}
