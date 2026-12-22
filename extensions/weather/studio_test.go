package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const richForecastJSON = `{
	"latitude": 31.22,
	"longitude": 121.46,
	"timezone": "Asia/Shanghai",
	"current": {
		"time": "2026-11-09T14:30",
		"temperature_2m": 18.4,
		"apparent_temperature": 17.2,
		"relative_humidity_2m": 58,
		"weather_code": 2,
		"wind_speed_10m": 14.4,
		"wind_direction_10m": 135,
		"surface_pressure": 1016.8,
		"is_day": 1
	},
	"hourly": {
		"time": [
			"2026-11-09T14:00", "2026-11-09T15:00", "2026-11-09T16:00", "2026-11-09T17:00",
			"2026-11-09T18:00", "2026-11-09T19:00", "2026-11-09T20:00", "2026-11-09T21:00",
			"2026-11-09T22:00", "2026-11-09T23:00", "2026-11-10T00:00", "2026-11-10T01:00",
			"2026-11-10T02:00", "2026-11-10T03:00", "2026-11-10T04:00", "2026-11-10T05:00",
			"2026-11-10T06:00", "2026-11-10T07:00", "2026-11-10T08:00", "2026-11-10T09:00",
			"2026-11-10T10:00", "2026-11-10T11:00", "2026-11-10T12:00", "2026-11-10T13:00"
		],
		"temperature_2m": [
			18.4, 18.8, 17.9, 16.8, 15.6, 14.9, 14.2, 13.7,
			13.3, 12.9, 12.5, 12.1, 11.8, 11.6, 11.4, 11.5,
			12.0, 13.1, 14.6, 16.2, 17.5, 18.9, 19.6, 20.1
		],
		"weather_code": [
			2, 2, 3, 3, 51, 51, 61, 3,
			3, 2, 2, 1, 1, 1, 0, 0,
			0, 1, 1, 2, 2, 1, 0, 0
		],
		"precipitation_probability": [
			10, 15, 25, 35, 55, 65, 70, 30,
			20, 10, 5, 0, 0, 0, 0, 0,
			0, 0, 5, 10, 15, 10, 5, 0
		],
		"uv_index": [
			5.4, 4.1, 2.3, 0.8, 0, 0, 0, 0,
			0, 0, 0, 0, 0, 0, 0, 0,
			0.4, 1.8, 3.6, 5.2, 6.1, 6.5, 6.2, 5.1
		]
	},
	"daily": {
		"time": ["2026-11-09", "2026-11-10", "2026-11-11", "2026-11-12", "2026-11-13", "2026-11-14", "2026-11-15"],
		"weather_code": [2, 1, 0, 61, 63, 2, 0],
		"temperature_2m_max": [20.1, 21.5, 22.0, 17.4, 16.2, 19.0, 20.8],
		"temperature_2m_min": [11.4, 12.0, 13.2, 10.8, 9.5, 11.2, 12.6],
		"precipitation_probability_max": [70, 15, 5, 80, 85, 25, 10],
		"uv_index_max": [6.5, 6.8, 7.1, 3.2, 2.9, 5.5, 6.4],
		"sunrise": ["2026-11-09T06:15", "2026-11-10T06:16", "2026-11-11T06:17", "2026-11-12T06:18", "2026-11-13T06:19", "2026-11-14T06:20", "2026-11-15T06:21"],
		"sunset": ["2026-11-09T16:59", "2026-11-10T16:59", "2026-11-11T16:58", "2026-11-12T16:57", "2026-11-13T16:57", "2026-11-14T16:56", "2026-11-15T16:56"]
	}
}`

func TestStudioQuerySnapshotStructuredFields(t *testing.T) {
	f := newFakeSite(t)
	f.serve("/v1/forecast", richForecastJSON)
	f.serve("/v1/air-quality", readFixture(t, "air-outlook.json"))
	f.serve("/v1/search", readFixture(t, "geo.json"))

	a := testApp(t, f, `{"cities":["上海","北京 39.9,116.4"],"temperature_unit":"celsius","wind_unit":"kmh"}`)

	res, err := a.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{
			Contribution: studioUI,
			Query:        studioQuerySnapshot,
			Placement:    wire.PlacementExtensionPage,
			Size:         wire.SizeFull,
			UIVersion:    18,
		},
	})
	if err != nil {
		t.Fatalf("studioQuery: %v", err)
	}

	var snap studioSnapshot
	if err := json.Unmarshal(res.Data, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.City.Name != "上海" || snap.City.Timezone != "Asia/Shanghai" {
		t.Fatalf("unexpected city: %+v", snap.City)
	}
	if len(snap.Cities) != 2 || !snap.Cities[0].Selected || snap.Cities[1].Selected {
		t.Fatalf("unexpected cities: %+v", snap.Cities)
	}
	if snap.Units.Temperature != "celsius" || snap.Units.TemperatureLabel != "°C" || snap.Units.WindLabel != "km/h" || snap.Units.PressureLabel != "hPa" {
		t.Fatalf("unexpected units: %+v", snap.Units)
	}
	if snap.Current.Temperature == nil || *snap.Current.Temperature != 18.4 ||
		snap.Current.ApparentTemperature == nil || *snap.Current.ApparentTemperature != 17.2 ||
		snap.Current.Humidity == nil || *snap.Current.Humidity != 58 ||
		snap.Current.WindSpeed == nil || *snap.Current.WindSpeed != 14.4 ||
		snap.Current.WindDirectionLabel != "东南风" ||
		snap.Current.UVIndex == nil || *snap.Current.UVIndex != 5.4 || snap.Current.UVLevel != "中等" ||
		snap.Current.PressureHPa == nil || *snap.Current.PressureHPa != 1016.8 ||
		snap.Current.Sunrise != "06:15" || snap.Current.Sunset != "16:59" {
		t.Fatalf("unexpected current: %+v", snap.Current)
	}
	if len(snap.Hourly) != 24 || snap.Hourly[0].Label != "14:00" || snap.Hourly[0].PrecipProbability == nil || *snap.Hourly[0].PrecipProbability != 10 {
		t.Fatalf("unexpected hourly: len=%d first=%+v", len(snap.Hourly), snap.Hourly[0])
	}
	if len(snap.Daily) != 7 || snap.Daily[0].Label != "今天" || snap.Daily[1].Label != "明天" || snap.Daily[0].High == nil || *snap.Daily[0].High != 20.1 {
		t.Fatalf("unexpected daily: len=%d first=%+v", len(snap.Daily), snap.Daily[0])
	}
	if !snap.Air.Available || snap.Air.EuropeanAQI == nil || *snap.Air.EuropeanAQI != 42 || snap.Air.PM25 == nil || *snap.Air.PM25 != 12.5 {
		t.Fatalf("unexpected air: %+v", snap.Air)
	}
	if !snap.Pollen.Available || len(snap.Pollen.Species) != 6 {
		t.Fatalf("unexpected pollen: %+v", snap.Pollen)
	}
	if !strings.Contains(snap.SummaryText, "上海天气") || !strings.Contains(snap.SummaryText, "1016.8 hPa") || !strings.Contains(snap.SummaryText, "紫外线 5.4") {
		t.Fatalf("unexpected summary_text: %q", snap.SummaryText)
	}

	// Switch city via query params and verify Fahrenheit + m/s conversion.
	b := testApp(t, f, `{"cities":["上海","北京 39.9,116.4"],"temperature_unit":"fahrenheit","wind_unit":"ms"}`)
	resBJ, err := b.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{
			Contribution: studioUI,
			Query:        studioQuerySnapshot,
			Params:       json.RawMessage(`{"city":"北京"}`),
		},
	})
	if err != nil {
		t.Fatalf("studioQuery beijing: %v", err)
	}
	var snapBJ studioSnapshot
	if err := json.Unmarshal(resBJ.Data, &snapBJ); err != nil {
		t.Fatalf("unmarshal beijing: %v", err)
	}
	if snapBJ.City.Name != "北京" || !snapBJ.Cities[1].Selected || snapBJ.Units.TemperatureLabel != "°F" || snapBJ.Units.WindLabel != "m/s" {
		t.Fatalf("unexpected beijing city/units: %+v %+v", snapBJ.City, snapBJ.Units)
	}
	if snapBJ.Current.Temperature == nil || *snapBJ.Current.Temperature != 65.1 || snapBJ.Current.WindSpeed == nil || *snapBJ.Current.WindSpeed != 4.0 {
		t.Fatalf("unexpected fahrenheit/ms conversion: %+v", snapBJ.Current)
	}
}

func TestStudioQueryAndActionErrorsAndAirFallback(t *testing.T) {
	f := newFakeSite(t)
	f.serve("/v1/forecast", richForecastJSON)
	f.serve("/v1/air-quality", `{"error":true}`)
	a := testApp(t, f, `{"cities":["上海","北京 39.9,116.4"]}`)

	// Air failure degrades gracefully while keeping forecast intact.
	res, err := a.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: studioUI, Query: studioQuerySnapshot},
	})
	if err != nil {
		t.Fatalf("air failure should still return snapshot: %v", err)
	}
	var snap studioSnapshot
	if err := json.Unmarshal(res.Data, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Air.Available || snap.Air.Error == "" || snap.Pollen.Available {
		t.Fatalf("expected degraded air and unavailable pollen: air=%+v pollen=%+v", snap.Air, snap.Pollen)
	}
	if snap.Current.Temperature == nil || *snap.Current.Temperature != 18.4 {
		t.Fatalf("expected forecast intact despite air failure: %+v", snap.Current)
	}

	// Unknown query, invalid JSON, unconfigured city.
	if _, err := a.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: studioUI, Query: "unknown"},
	}); code(err) != "invalid" {
		t.Fatalf("unknown query: got %v", err)
	}
	if _, err := a.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: studioUI, Query: studioQuerySnapshot, Params: json.RawMessage(`{bad}`)},
	}); code(err) != "invalid" {
		t.Fatalf("malformed params: got %v", err)
	}
	if _, err := a.studioQuery(context.Background(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: studioUI, Query: studioQuerySnapshot, Params: json.RawMessage(`{"city":"未配置城市"}`)},
	}); code(err) != "invalid" {
		t.Fatalf("unconfigured city: got %v", err)
	}

	// Unknown action rejected.
	if _, err := a.studioAction(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: studioUI, Action: "delete_all"},
	}); code(err) != "invalid" {
		t.Fatalf("unknown action: got %v", err)
	}
}

func TestStudioActionRefreshAndRPCEndToEnd(t *testing.T) {
	f := newFakeSite(t)
	f.serve("/v1/forecast", richForecastJSON)
	f.serve("/v1/air-quality", readFixture(t, "air-unavailable.json"))
	a := testApp(t, f, `{"cities":["上海","北京 39.9,116.4"]}`)

	run := exttest.Serve(t, program(a))
	enc := json.NewEncoder(run.ToProgram)
	rd := bufio.NewReader(run.FromProgram)

	callRPC := func(id string, method string, params any) (json.RawMessage, *wire.RPCError) {
		t.Helper()
		rawParams, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc.Encode(map[string]any{"id": id, "method": method, "params": json.RawMessage(rawParams)}); err != nil {
			t.Fatal(err)
		}
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read rpc %s: %v", method, err)
		}
		var resp struct {
			Result json.RawMessage `json:"result"`
			Error  *wire.RPCError  `json:"error"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("unmarshal rpc %s: %v", method, err)
		}
		return resp.Result, resp.Error
	}

	// Initialize extension over stdio RPC.
	_, rpcErr := callRPC("1", wire.MethodInitialize, wire.InitializeParams{
		Protocol: ext.Protocol,
		Config:   json.RawMessage(`{"cities":["上海","北京 39.9,116.4"]}`),
		Hub:      wire.HubInfo{Role: wire.HubRoleCenter, Timezone: "Asia/Shanghai"},
	})
	if rpcErr != nil {
		t.Fatalf("initialize: %+v", rpcErr)
	}

	// 1. ui.query("snapshot") loads Shanghai and caches it.
	qRaw, rpcErr := callRPC("2", "ui.query", wire.UIQueryParams{
		Contribution: studioUI,
		Query:        studioQuerySnapshot,
		Placement:    wire.PlacementExtensionPage,
		Size:         wire.SizeFull,
		UIVersion:    18,
	})
	if rpcErr != nil {
		t.Fatalf("ui.query: %+v", rpcErr)
	}
	var qRes wire.UIQueryResult
	if err := json.Unmarshal(qRaw, &qRes); err != nil {
		t.Fatal(err)
	}
	var snap1 studioSnapshot
	if err := json.Unmarshal(qRes.Data, &snap1); err != nil {
		t.Fatal(err)
	}
	if snap1.City.Name != "上海" || snap1.Pollen.Available {
		t.Fatalf("unexpected initial query snapshot: city=%q pollen=%+v", snap1.City.Name, snap1.Pollen)
	}
	if hits := f.hit("/v1/forecast"); hits != 1 {
		t.Fatalf("expected 1 forecast hit after query, got %d", hits)
	}

	// 2. ui.action("refresh") bypasses cache and returns toast + updated snapshot.
	aRaw, rpcErr := callRPC("3", "ui.action", wire.UIParams{
		Contribution: studioUI,
		Action:       studioActionRefresh,
		Params:       json.RawMessage(`{"city":"上海"}`),
		Placement:    wire.PlacementExtensionPage,
		Size:         wire.SizeFull,
		UIVersion:    18,
	})
	if rpcErr != nil {
		t.Fatalf("ui.action refresh: %+v", rpcErr)
	}
	var aRes wire.UIBundleActionResult
	if err := json.Unmarshal(aRaw, &aRes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(aRes.Toast, "已刷新") || !strings.Contains(aRes.Toast, "上海") {
		t.Fatalf("unexpected toast: %q", aRes.Toast)
	}
	var snap2 studioSnapshot
	if err := json.Unmarshal(aRes.Data, &snap2); err != nil {
		t.Fatal(err)
	}
	if snap2.City.Name != "上海" {
		t.Fatalf("unexpected refresh city: %q", snap2.City.Name)
	}
	if hits := f.hit("/v1/forecast"); hits != 2 {
		t.Fatalf("refresh action did not bypass cache: hits=%d, want 2", hits)
	}

	// 3. ui.action("refresh") supports legacy Values["city"] fallback for city switching.
	aRawBJ, rpcErr := callRPC("4", "ui.action", wire.UIParams{
		Contribution: studioUI,
		Action:       studioActionRefresh,
		Values:       map[string]string{"city": "北京"},
		Placement:    wire.PlacementExtensionPage,
		Size:         wire.SizeFull,
		UIVersion:    18,
	})
	if rpcErr != nil {
		t.Fatalf("ui.action legacy values city: %+v", rpcErr)
	}
	var aResBJ wire.UIBundleActionResult
	if err := json.Unmarshal(aRawBJ, &aResBJ); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(aResBJ.Toast, "北京") {
		t.Fatalf("expected Beijing toast, got %q", aResBJ.Toast)
	}
	_ = run.ToProgram.Close()
	if err := <-run.Exited; err != nil && err != io.EOF {
		t.Fatalf("server exit: %v", err)
	}
}

func TestStudioConcurrentQueriesAndActionsNoRace(t *testing.T) {
	f := newFakeSite(t)
	f.serve("/v1/forecast", richForecastJSON)
	f.serve("/v1/air-quality", readFixture(t, "air-outlook.json"))
	a := testApp(t, f, `{"cities":["上海","北京 39.9,116.4"]}`)

	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"cities":["上海","北京 39.9,116.4"],"temperature_unit":"celsius","wind_unit":"kmh"}`),
	}}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 12 {
				_, _ = a.init(ctx, in, nil)
			}
		}()
		go func() {
			defer wg.Done()
			for range 12 {
				res, err := a.studioQuery(ctx, &ext.QueryRequest{
					UIQueryParams: wire.UIQueryParams{Contribution: studioUI, Query: studioQuerySnapshot},
				})
				if err != nil || len(res.Data) == 0 {
					t.Errorf("concurrent studioQuery failed: %v", err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 12 {
				res, err := a.studioAction(ctx, &ext.UIRequest{
					UIParams: wire.UIParams{
						Contribution: studioUI,
						Action:       studioActionRefresh,
						Params:       json.RawMessage(`{"city":"北京"}`),
					},
				})
				if err != nil || len(res.Data) == 0 {
					t.Errorf("concurrent studioAction failed: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestManifestWebBundleFilesMatchDisk(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var studio *wire.UIItem
	for i := range m.Contributes.UI {
		if m.Contributes.UI[i].ID == studioUI {
			studio = &m.Contributes.UI[i]
			break
		}
	}
	if studio == nil || studio.WebBundle == nil {
		t.Fatal("missing studio web_bundle declaration in manifest")
	}
	bundleRoot := filepath.Join("web", string(studio.WebBundle.Tier), studioUI)
	var actual []wire.WebBundleFile
	err := filepath.WalkDir(bundleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(bundleRoot, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		actual = append(actual, wire.WebBundleFile{
			Path:   filepath.ToSlash(rel),
			Sha256: hex.EncodeToString(sum[:]),
			Bytes:  int64(len(data)),
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", bundleRoot, err)
	}
	slices.SortFunc(actual, func(a, b wire.WebBundleFile) int {
		return strings.Compare(a.Path, b.Path)
	})
	if !slices.Equal(studio.WebBundle.Files, actual) {
		t.Fatalf("manifest web_bundle.files mismatch:\nmanifest: %+v\ndisk:     %+v", studio.WebBundle.Files, actual)
	}
	if !slices.ContainsFunc(actual, func(f wire.WebBundleFile) bool { return f.Path == studio.WebBundle.Entry }) {
		t.Fatalf("entry %q not present in web_bundle.files", studio.WebBundle.Entry)
	}
}
