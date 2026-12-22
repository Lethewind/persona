package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func testBundle(t *testing.T, seed func(*vault.Service)) *vaultApp {
	t.Helper()
	app := newVaultApp()
	app.configure(t.Context(), t.TempDir(), testVaultKey, "en", nil)
	open, _ := app.snapshot()
	if seed != nil {
		seed(open.service)
	}
	return app
}

func queryData(t *testing.T, app *vaultApp, name, params string) string {
	t.Helper()
	res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name, Params: json.RawMessage(params), ViewerDeviceID: testDeviceID}})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(res.Data)
}

func runAction(t *testing.T, app *vaultApp, name, params string, device wire.ViewerDeviceID) (*wire.UIBundleActionResult, error) {
	t.Helper()
	return app.bundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: name, Params: json.RawMessage(params), ViewerDeviceID: device}})
}

func mustAction(t *testing.T, app *vaultApp, name, params string) *wire.UIBundleActionResult {
	t.Helper()
	res, err := runAction(t, app, name, params, testDeviceID)
	if err != nil || res == nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func rejectAction(t *testing.T, app *vaultApp, name, params, code string) {
	t.Helper()
	res, err := runAction(t, app, name, params, testDeviceID)
	var rpc *ext.Error
	if res != nil || !errors.As(err, &rpc) || rpc.Code != code {
		t.Fatalf("%s: expected %s, got %v", name, code, err)
	}
}

func TestBundleMaskedQueries(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	app.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	open, _ := app.snapshot()
	initial, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	version := initial.Version
	for _, record := range []vault.Record{
		{ID: "doc", Title: "Passport PRIVATE-DOCUMENT", SubjectID: "subj_self", TemplateID: "document", Fields: map[string]string{"doc_type": "Passport", "doc_number": "PRIVATE-DOCUMENT", "expiry_date": "2026-04-01"}},
		{ID: "later", SubjectID: "subj_self", TemplateID: "document", Fields: map[string]string{"doc_number": "AFTER-WINDOW", "expiry_date": "2026-04-02"}},
		{ID: "bank", SubjectID: "subj_self", TemplateID: "bank_card", Fields: map[string]string{"card_number": "PRIVATE-CARD"}},
		{ID: "custom", SubjectID: "subj_self", TemplateID: "custom", Fields: map[string]string{"entries": "Label: PRIVATE-CUSTOM"}},
	} {
		var err error
		version, err = open.service.Save(vault.ActorOwnerUI, version, vault.Change{Record: &record})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []vault.SensitivityChange{
		{RecordID: "custom", FieldKey: "entries", Level: vault.L3},
		{RecordID: "rec_id", FieldKey: "name", Level: vault.L3},
		{RecordID: "rec_phone", FieldKey: "phone", Level: vault.L3},
	} {
		var err error
		version, err = open.service.SetSensitivity(vault.ActorOwnerUI, version, change)
		if err != nil {
			t.Fatal(err)
		}
	}
	overview := queryData(t, app, "overview", "{}")
	var o bundleOverview
	if err := json.Unmarshal([]byte(overview), &o); err != nil {
		t.Fatal(err)
	}
	if o.Status != "ready" || o.KeyMode != "manual_key" || o.Locale != "en" || o.Version != version || len(o.Records) != 8 || o.Counts["document"] != 2 || len(o.Templates) != 13 || len(o.Subjects) != 2 || len(o.ExpiryAlerts) != 1 || o.ExpiryAlerts[0].DaysLeft != 90 || o.MyCard.IdentityID != "rec_id" || len(o.MyCard.Fields) == 0 {
		t.Fatal("incomplete overview")
	}
	verify := func(data string) {
		t.Helper()
		for _, value := range []string{"PRIVATE-DOCUMENT", "AFTER-WINDOW", "PRIVATE-CARD", "PRIVATE-CUSTOM", "6222000000009999", "示例收件人", "00012345678", "示例路42号8楼", "TEST00001234", "plain_value"} {
			if strings.Contains(data, value) {
				t.Fatalf("query disclosed %q", value)
			}
		}
	}
	verify(overview)
	for _, record := range o.Records {
		raw := queryData(t, app, "record", fmt.Sprintf(`{"id":%q}`, record.ID))
		verify(raw)
		var r bundleRecord
		if json.Unmarshal([]byte(raw), &r) != nil || r.ID != record.ID || r.Subject.ID != record.SubjectID || r.Version != version || len(r.Fields) == 0 {
			t.Fatal("missing record data")
		}
		for _, f := range r.Fields {
			if f.Sensitive != (f.Level == vault.L3) || f.Copyable == f.Sensitive || f.Display == "" {
				t.Fatal("incorrect field projection")
			}
			if f.Level == vault.L3 && !strings.Contains(f.Display, "****") {
				t.Fatal("L3 field without mask")
			}
			if f.Key == "title" && f.Display != "示例科技有限公司" {
				t.Fatal("missing L1 plaintext")
			}
		}
		if r.ID == "rec_inv" && (len(r.Presets) < 2 || !strings.Contains(raw, "invoice_full")) {
			t.Fatal("missing presets")
		}
	}
	for _, input := range [][2]string{{"record", "{}"}, {"record", `{"id":"doc","reveal":true}`}, {"record", `{"id":"missing"}`}, {"overview", `{"id":"doc"}`}, {"unknown", "{}"}} {
		if res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: input[0], Params: json.RawMessage(input[1])}}); err == nil || res != nil {
			t.Fatal("invalid query accepted")
		}
	}
}

func TestBundleMyCardAddressSensitivity(t *testing.T) {
	const want = "Sample 00012345678 甲省乙市丙区示例路"
	for _, tc := range []struct {
		field     string
		sensitive bool
	}{
		{"postal_code", false},
		{"detail", true},
	} {
		t.Run(tc.field, func(t *testing.T) {
			app := testBundle(t, nil)
			open, _ := app.snapshot()
			id, version, err := open.service.EditRecord(vault.ActorOwnerUI, 0, vault.RecordEdit{
				TemplateID: "address",
				Fields: map[string]string{
					"recipient": "Sample", "phone": "00012345678",
					"province": "甲省", "city": "乙市", "district": "丙区",
					"detail": "示例路", "postal_code": "000000",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			mustAction(t, app, "update_sensitivity", fmt.Sprintf(`{"version":%d,"id":%q,"field":%q,"level":3}`, version, id, tc.field))

			var o bundleOverview
			if err := json.Unmarshal([]byte(queryData(t, app, "overview", "{}")), &o); err != nil {
				t.Fatal(err)
			}
			if len(o.Records) != 1 || o.MyCard.AddressID != id || o.Records[0].MaxLevel != vault.L3 {
				t.Fatal("expected a default address with an L3 field")
			}
			if o.MyCard.AddressSensitive != tc.sensitive {
				t.Fatalf("address_sensitive = %t, want %t", o.MyCard.AddressSensitive, tc.sensitive)
			}
			params := fmt.Sprintf(`{"id":%q,"recipe":"delivery_full"}`, id)
			if tc.sensitive {
				rejectAction(t, app, "copy_bundle", params, "sensitive")
				res := mustAction(t, app, "copy_sensitive", params)
				if res.ProtectedCopy == nil || res.ProtectedCopy.Value != want || res.Data != nil {
					t.Fatal("expected protected delivery copy only")
				}
				return
			}
			res := mustAction(t, app, "copy_bundle", params)
			var data struct{ Text string }
			if json.Unmarshal(res.Data, &data) != nil || data.Text != want || res.ProtectedCopy != nil {
				t.Fatal("expected ordinary delivery text without the postal code")
			}
		})
	}
}

func TestBundleMyCardAddressCopyPreference(t *testing.T) {
	app := testBundle(t, nil)
	mustAction(t, app, "save_record", `{"version":0,"template_id":"address","fields":{
		"recipient":"Sample","phone":"00012345678","province":"甲省","city":"乙市",
		"district":"丙区","detail":"示例路","postal_code":"000000"}}`)
	overview := func() bundleOverview {
		t.Helper()
		var o bundleOverview
		if err := json.Unmarshal([]byte(queryData(t, app, "overview", "{}")), &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	delivery := []string{"recipient", "phone", "province", "city", "district", "detail"}
	withPostal := append(slices.Clone(delivery), "postal_code")
	const text = "Sample 00012345678 甲省乙市丙区示例路"
	save := func(preferred []string) {
		t.Helper()
		fields, err := json.Marshal(preferred)
		if err != nil {
			t.Fatal(err)
		}
		mustAction(t, app, "save_copy_preference", fmt.Sprintf(`{"version":%d,"template_id":"address","fields":%s}`, overview().Version, fields))
	}
	check := func(preferred, effective []string, sensitive bool, want string) {
		t.Helper()
		o := overview()
		card := o.MyCard
		if !slices.Equal(o.CopyPreferences["address"], preferred) || !slices.Equal(card.AddressCopyFields, effective) || card.AddressSensitive != sensitive {
			t.Fatalf("preferences %v, fields %v, sensitive %t", o.CopyPreferences, card.AddressCopyFields, card.AddressSensitive)
		}
		fields, err := json.Marshal(card.AddressCopyFields)
		if err != nil {
			t.Fatal(err)
		}
		params := fmt.Sprintf(`{"id":%q,"fields":%s}`, card.AddressID, fields)
		if sensitive {
			rejectAction(t, app, "copy_bundle", params, "sensitive")
			res := mustAction(t, app, "copy_sensitive", params)
			if c := res.ProtectedCopy; c == nil || c.Value != want || c.ClearAfterSeconds != 60 || res.Data != nil {
				t.Fatal("expected protected address copy only")
			}
			return
		}
		res := mustAction(t, app, "copy_bundle", params)
		var data struct{ Text string }
		if json.Unmarshal(res.Data, &data) != nil || data.Text != want || res.ProtectedCopy != nil {
			t.Fatalf("ordinary address copy = %q, want %q", data.Text, want)
		}
	}
	check(nil, delivery, false, text)
	save(withPostal)
	check(withPostal, withPostal, false, text+" 000000")
	o := overview()
	mustAction(t, app, "update_sensitivity", fmt.Sprintf(`{"version":%d,"id":%q,"field":"postal_code","level":3}`, o.Version, o.MyCard.AddressID))
	check(withPostal, withPostal, true, text+" 000000")

	partial := []string{"detail", "address_type", "city"}
	save(partial)
	check(partial, []string{"detail", "city"}, false, "乙市示例路")
	save(withPostal)
	check(withPostal, withPostal, true, text+" 000000")
	save([]string{})
	check(nil, delivery, false, text)
	if overview().CopyPreferences != nil {
		t.Fatal("reset should omit copy_preferences")
	}
	save([]string{"address_type"})
	check([]string{"address_type"}, delivery, false, text)
	o = overview()
	mustAction(t, app, "save_record", fmt.Sprintf(`{"version":%d,"id":%q,"fields":{"phone":""}}`, o.Version, o.MyCard.AddressID))
	check([]string{"address_type"}, []string{"recipient", "province", "city", "district", "detail"}, false, "Sample 甲省乙市丙区示例路")
}

func TestBundleCopyAndReveal(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	for _, tc := range []struct{ name, params, want string }{
		{"copy_field", `{"id":"rec_phone","field":"phone"}`, "00012345678"},
		{"copy_bundle", `{"id":"rec_addr","recipe":"delivery_full"}`, "示例收件人 00012345678 北京市北京市朝阳区示例路42号8楼"},
		{"copy_bundle", `{"id":"rec_addr","fields":["phone","detail"]}`, "00012345678 示例路42号8楼"},
	} {
		res := mustAction(t, app, tc.name, tc.params)
		var data struct{ Text string }
		if json.Unmarshal(res.Data, &data) != nil || data.Text != tc.want || res.ProtectedCopy != nil {
			t.Errorf("wrong result for %s", tc.name)
		}
	}
	for _, params := range []string{`{"id":"rec_inv","field":"bank_account"}`, `{"id":"rec_inv","fields":["title","bank_account"]}`, `{"id":"rec_inv","recipe":"invoice_full"}`} {
		name := "copy_bundle"
		if strings.Contains(params, `"field"`) {
			name = "copy_field"
		}
		res, err := runAction(t, app, name, params, testDeviceID)
		if res != nil || err == nil || !strings.Contains(err.Error(), "copy_sensitive") {
			t.Fatal("ordinary copy allowed L3")
		}
		if res, err := runAction(t, app, "copy_sensitive", params, ""); res != nil || err == nil {
			t.Fatal("protected copy allowed an unknown device")
		}
		res = mustAction(t, app, "copy_sensitive", params)
		c := res.ProtectedCopy
		if c == nil || c.ClearAfterSeconds != 60 || c.Label == "" || c.Toast == "" || !strings.Contains(c.Value, "6222000000009999") || res.Data != nil || res.View != nil {
			t.Fatal("missing host-only copy")
		}
		res.ProtectedCopy = nil
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), "6222000000009999") {
			t.Fatal("copy leaked outside protected_copy")
		}
	}
	for _, name := range []string{"copy_field", "copy_bundle", "copy_sensitive", "reveal_sensitive"} {
		rejectAction(t, app, name, `{"id":"rec_inv","field":"bank_account","viewer_device_id":"dev_0123456789ab"}`, "invalid")
	}
	if res, err := runAction(t, app, "reveal_sensitive", `{"id":"rec_inv"}`, "invalid"); res != nil || err == nil {
		t.Fatal("unverified reveal")
	}
	reveal := mustAction(t, app, "reveal_sensitive", `{"id":"rec_inv"}`)
	if !strings.Contains(string(reveal.Data), "6222000000009999") || strings.Contains(string(reveal.Data), "示例收件人") || strings.Contains(queryData(t, app, "record", `{"id":"rec_inv"}`), "6222000000009999") {
		t.Fatal("reveal did not stay scoped to one response")
	}
}

func TestBundleRegistration(t *testing.T) {
	app := newVaultApp()
	p := programWithApp(app)
	page := p.UI["personal-profile"]
	fallback := p.UI["declarative"]
	if page.BundleAction == nil || page.Query == nil || fallback.BundleAction != nil || fallback.Query != nil || fallback.Action == nil || fallback.Render == nil {
		t.Fatal("navigation page must bind BundleAction and Query while declarative stays fallback-only")
	}
	h := exttest.StartWith(t, manifest, exttest.Serve(t, p), func(init *wire.InitializeParams) { init.Secrets = map[string]string{"vault_key": testVaultKey} })
	var result wire.UIQueryResult
	query := wire.UIQueryParams{Contribution: "personal-profile", Query: "overview", Placement: wire.PlacementNavPage, Size: wire.SizeFull, UIVersion: 18, Locale: "zh-Hans"}
	if err := h.Call("ui.query", query, &result); err != nil || !strings.Contains(string(result.Data), "zh-Hans") {
		t.Fatal("query RPC", err)
	}
	var receipt wire.UIBundleActionResult
	action := wire.UIParams{Contribution: query.Contribution, Placement: query.Placement, Size: query.Size, UIVersion: 18, Action: "save_mycard", Params: json.RawMessage(`{"version":0,"name":"Sample"}`), ViewerDeviceID: testDeviceID}
	if err := h.Call("ui.action", action, &receipt); err != nil || !strings.Contains(string(receipt.Data), `"version":1`) {
		t.Fatal("action RPC", err)
	}
	// Verify L3 copy_sensitive and reveal_sensitive through RPC dispatch on the navigation page.
	create := wire.UIParams{Contribution: query.Contribution, Placement: query.Placement, Size: query.Size, UIVersion: 18, Action: "save_record", Params: json.RawMessage(`{"version":1,"template_id":"bank_card","fields":{"account_alias":"Savings","card_number":"6222000011118888"}}`), ViewerDeviceID: testDeviceID}
	var created wire.UIBundleActionResult
	if err := h.Call("ui.action", create, &created); err != nil {
		t.Fatal("save_record RPC", err)
	}
	var createdRec bundleReceipt
	if err := json.Unmarshal(created.Data, &createdRec); err != nil || createdRec.ID == "" {
		t.Fatalf("bad save_record receipt: %s", created.Data)
	}
	copyReq := wire.UIParams{Contribution: query.Contribution, Placement: query.Placement, Size: query.Size, UIVersion: 18, Action: "copy_sensitive", Params: json.RawMessage(fmt.Sprintf(`{"id":%q,"field":"card_number"}`, createdRec.ID)), ViewerDeviceID: testDeviceID}
	var copyRes wire.UIBundleActionResult
	if err := h.Call("ui.action", copyReq, &copyRes); err != nil || copyRes.ProtectedCopy == nil || copyRes.ProtectedCopy.Value != "6222000011118888" || copyRes.ProtectedCopy.ClearAfterSeconds != 60 || len(copyRes.Data) != 0 {
		t.Fatalf("copy_sensitive RPC mismatch: %+v, err=%v", copyRes, err)
	}
	revealReq := wire.UIParams{Contribution: query.Contribution, Placement: query.Placement, Size: query.Size, UIVersion: 18, Action: "reveal_sensitive", Params: json.RawMessage(fmt.Sprintf(`{"id":%q}`, createdRec.ID)), ViewerDeviceID: testDeviceID}
	var revealRes wire.UIBundleActionResult
	if err := h.Call("ui.action", revealReq, &revealRes); err != nil || !strings.Contains(string(revealRes.Data), "6222000011118888") {
		t.Fatalf("reveal_sensitive RPC mismatch: %+v, err=%v", revealRes, err)
	}
	action.Action = "save_copy_preference"
	action.Params = json.RawMessage(`{"version":2,"template_id":"bank_card","fields":["account_alias","card_number"]}`)
	var saved wire.UIBundleActionResult
	if err := h.Call("ui.action", action, &saved); err != nil {
		t.Fatal("save_copy_preference RPC", err)
	}
	var data bundleReceipt
	if json.Unmarshal(saved.Data, &data) != nil || data.Version != 3 || saved.Toast == "" || !slices.Equal(data.Invalidate, []string{"overview"}) {
		t.Fatalf("bad preference receipt: %+v", saved)
	}
	if err := h.Call("ui.query", query, &result); err != nil {
		t.Fatal(err)
	}
	var o bundleOverview
	if json.Unmarshal(result.Data, &o) != nil || o.Version != data.Version || !slices.Equal(o.CopyPreferences["bank_card"], []string{"account_alias", "card_number"}) {
		t.Fatalf("preference did not round trip: %v", o.CopyPreferences)
	}
}

func TestManifestWebBundleFilesMatchDisk(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var page *wire.UIItem
	for i := range m.Contributes.UI {
		if m.Contributes.UI[i].ID == "personal-profile" {
			page = &m.Contributes.UI[i]
			break
		}
	}
	if page == nil || page.WebBundle == nil {
		t.Fatal("missing personal-profile web_bundle declaration in manifest")
	}
	wb := page.WebBundle
	if page.FallbackUI != "declarative" || wb.Tier != wire.WebBundleTierPrivileged || wb.Entry != "index.html" {
		t.Fatalf("unexpected web_bundle header: fallback=%q tier=%q entry=%q", page.FallbackUI, wb.Tier, wb.Entry)
	}
	wantQueries := []string{"overview", "record"}
	if !slices.Equal(wb.AllowedQueries, wantQueries) {
		t.Fatalf("allowed_queries mismatch: got %v, want %v", wb.AllowedQueries, wantQueries)
	}
	wantActions := []string{
		"copy_bundle", "copy_field", "copy_sensitive",
		"delete_custom_type", "delete_record", "delete_subject",
		"lock", "reveal_ordinary", "reveal_sensitive",
		"save_copy_preference", "save_custom_type", "save_mycard", "save_record", "save_subject",
		"security_action", "unlock", "update_sensitivity",
	}
	if !slices.Equal(wb.AllowedActions, wantActions) {
		t.Fatalf("allowed_actions mismatch: got %v, want %v", wb.AllowedActions, wantActions)
	}
	if meta, ok := wb.ActionMetadata["reveal_ordinary"]; ok && meta.Verify != "" {
		t.Fatalf("reveal_ordinary must not require verify metadata, got %+v", meta)
	}
	for _, sensitiveAction := range []string{"copy_sensitive", "reveal_sensitive"} {
		meta, ok := wb.ActionMetadata[sensitiveAction]
		if !ok || meta.Verify != wire.WebBundleVerificationBiometricOrConfirm {
			t.Fatalf("action_metadata[%q] must require biometric_or_confirm, got %+v", sensitiveAction, meta)
		}
	}
	for _, destructiveAction := range []string{"delete_custom_type", "delete_record", "delete_subject"} {
		meta, ok := wb.ActionMetadata[destructiveAction]
		if !ok || !meta.Confirm || !meta.Destructive {
			t.Fatalf("action_metadata[%q] must require confirm+destructive, got %+v", destructiveAction, meta)
		}
	}
	bundleRoot := filepath.Join("web", string(wb.Tier), page.ID)
	var actual []wire.WebBundleFile
	var totalBytes int64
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
		totalBytes += int64(len(data))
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
	if !slices.Equal(wb.Files, actual) {
		t.Fatalf("manifest web_bundle.files mismatch:\nmanifest: %+v\ndisk:     %+v", wb.Files, actual)
	}
	if !slices.ContainsFunc(actual, func(f wire.WebBundleFile) bool { return f.Path == wb.Entry }) {
		t.Fatalf("entry %q not present in web_bundle.files", wb.Entry)
	}
	if totalBytes > 2097152 {
		t.Fatalf("web_bundle exceeds 2 MiB budget: %d bytes", totalBytes)
	}
}

func TestBundleConcurrentWrites(t *testing.T) {
	app := testBundle(t, nil)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := runAction(t, app, "save_record", `{"version":0,"template_id":"contact","fields":{"email":"test@example.com"}}`, testDeviceID)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
			continue
		}
		var rpc *ext.Error
		if !errors.As(err, &rpc) || rpc.Code != "conflict" {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatal("exactly one write must win")
	}
}

func TestBundleEditLifecycle(t *testing.T) {
	app := testBundle(t, nil)
	write := func(name, params string, version uint64) string {
		t.Helper()
		res := mustAction(t, app, name, params)
		var receipt bundleReceipt
		if err := json.Unmarshal(res.Data, &receipt); err != nil || receipt.Version != version || res.Toast == "" {
			t.Fatalf("bad receipt for %s: %v", name, err)
		}
		return receipt.ID
	}
	write("save_mycard", `{"version":0,"name":"Sample","display_name":"Public","phone":"00012345678"}`, 1)
	write("save_mycard", `{"version":1,"name":"Updated"}`, 2)
	var o bundleOverview
	if err := json.Unmarshal([]byte(queryData(t, app, "overview", "")), &o); err != nil || !strings.Contains(o.MyCard.PublicSummary, "000****5678") || !strings.Contains(o.MyCard.PublicSummary, "Public") {
		t.Fatal("card update discarded omitted fields")
	}
	rejectAction(t, app, "save_mycard", `{"version":1,"name":"Stale"}`, "conflict")
	subject := write("save_subject", `{"version":2,"kind":"person","title":"Test"}`, 3)
	write("save_subject", fmt.Sprintf(`{"version":3,"id":%q,"kind":"organization","title":"Office"}`, subject), 4)
	record := write("save_record", fmt.Sprintf(`{"version":4,"template_id":"custom","subject_id":%q,"fields":{"category":"Team","entries":"Code: PRIVATE-CUSTOM"}}`, subject), 5)
	if record == "" || subject == "" {
		t.Fatal("missing IDs")
	}
	rejectAction(t, app, "delete_subject", fmt.Sprintf(`{"version":5,"id":%q}`, subject), "in_use")
	write("update_sensitivity", fmt.Sprintf(`{"version":5,"id":%q,"field":"entries","level":3}`, record), 6)
	write("save_record", fmt.Sprintf(`{"version":6,"id":%q,"pinned":true,"fields":{"category":"Edited"}}`, record), 7)
	q := fmt.Sprintf(`{"id":%q}`, record)
	raw := queryData(t, app, "record", q)
	if !strings.Contains(raw, "Edited") || !strings.Contains(raw, "Office") || strings.Contains(raw, "PRIVATE-CUSTOM") || !strings.Contains(raw, `"sensitive":true`) {
		t.Fatal("record edit lost masking, metadata or subject")
	}
	selection := fmt.Sprintf(`{"id":%q,"field":"entries"}`, record)
	rejectAction(t, app, "copy_field", selection, "sensitive")
	if res := mustAction(t, app, "copy_sensitive", selection); res.ProtectedCopy == nil || !strings.Contains(res.ProtectedCopy.Value, "PRIVATE-CUSTOM") || res.Data != nil {
		t.Fatal("edited record lost a protected field")
	}
	rejectAction(t, app, "update_sensitivity", fmt.Sprintf(`{"version":7,"id":%q,"field":"entries","level":1}`, record), "confirmation_required")
	write("update_sensitivity", fmt.Sprintf(`{"version":7,"id":%q,"field":"entries","level":1,"confirmed":true}`, record), 8)
	if !strings.Contains(queryData(t, app, "record", q), "PRIVATE-CUSTOM") {
		t.Fatal("L1 level not applied")
	}
	write("delete_record", fmt.Sprintf(`{"version":8,"id":%q}`, record), 9)
	write("delete_subject", fmt.Sprintf(`{"version":9,"id":%q}`, subject), 10)
	if raw := queryData(t, app, "overview", ""); strings.Contains(raw, record) || strings.Contains(raw, subject) {
		t.Fatal("deleted items still present")
	}
}

func TestBundleSecurityAndIdleLock(t *testing.T) {
	app := testBundle(t, nil)
	now := time.Now()
	app.now = func() time.Time { return now }
	check := func(status, mode string) {
		t.Helper()
		raw := queryData(t, app, "overview", "{}")
		var o bundleOverview
		if json.Unmarshal([]byte(raw), &o) != nil || o.Status != status || o.KeyMode != mode || strings.Contains(raw, "test-pass") || status != "ready" && (o.MyCard != nil || len(o.Records) > 0 || len(o.Subjects) > 0) {
			t.Fatalf("incorrect overview for %s/%s", status, mode)
		}
	}
	mustAction(t, app, "save_mycard", `{"version":0,"name":"Example"}`)
	rejectAction(t, app, "security_action", `{"operation":"enable_passphrase","new_passphrase":"test-pass-one","confirm_passphrase":"test-pass-one"}`, "invalid")
	mustAction(t, app, "security_action", `{"operation":"enable_passphrase","new_passphrase":"test-pass-one","confirm_passphrase":"test-pass-one","confirmed":true}`)
	check("ready", "passphrase")
	now = now.Add(14 * time.Minute)
	check("ready", "passphrase")
	now = now.Add(time.Minute)
	check("locked_passphrase", "passphrase")
	if res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "record", Params: json.RawMessage(`{"id":"any"}`)}}); res != nil || err == nil {
		t.Fatal("locked record query")
	}
	for _, name := range []string{"save_mycard", "save_copy_preference", "copy_sensitive", "copy_bundle", "reveal_ordinary", "reveal_sensitive", "delete_record", "security_action"} {
		rejectAction(t, app, name, "{}", "locked")
	}
	rejectAction(t, app, "unlock", `{"passphrase":"test-pass-bad"}`, "invalid_key")
	mustAction(t, app, "unlock", `{"passphrase":"test-pass-one"}`)
	mustAction(t, app, "security_action", `{"operation":"change_passphrase","current_passphrase":"test-pass-one","new_passphrase":"test-pass-two","confirm_passphrase":"test-pass-two","confirmed":true}`)
	mustAction(t, app, "lock", "{}")
	check("locked_passphrase", "passphrase")
	rejectAction(t, app, "unlock", `{"passphrase":"test-pass-one"}`, "invalid_key")
	mustAction(t, app, "unlock", `{"passphrase":"test-pass-two"}`)
	mustAction(t, app, "security_action", `{"operation":"disable_passphrase","current_passphrase":"test-pass-two","confirmed":true}`)
	check("ready", "manual_key")
	app.configure(t.Context(), t.TempDir(), "", "en", nil)
	check("needs_key", "manual_key")
	h := keyHost{}
	app = h.start(t, t.TempDir(), "")
	check("ready", "host_secret")
}

func TestBundleRejectsMalformedAndOversizedRequests(t *testing.T) {
	app := testBundle(t, nil)
	for _, tc := range [][2]string{
		{"unknown", "{}"}, {"save_record", "null"}, {"delete_record", "{}"}, {"delete_subject", "{}"}, {"save_subject", "{}"},
		{"save_mycard", `{"name":"Test","name":"Test"}`},
		{"save_copy_preference", `{"version":0,"template_id":"address"}`},
		{"save_copy_preference", `{"version":0,"template_id":"custom","fields":["entries"]}`},
		{"save_record", `{"template_id":"contact","fields":{"email":"test@example.com"},"sensitivity":1}`},
		{"copy_field", `{"id":"id","field":"name","recipe":"phone_only"}`},
		{"copy_bundle", `{"id":"id","fields":["phone"],"recipe":"phone_only"}`},
		{"copy_sensitive", `{"id":"id"}`}, {"update_sensitivity", `{"id":"id"}`},
		{"security_action", `{"operation":"reset","confirmed":true}`},
	} {
		rejectAction(t, app, tc[0], tc[1], "invalid")
	}
	res := mustAction(t, app, "save_record", fmt.Sprintf(`{"template_id":"document","fields":{"doc_number":%q}}`, strings.Repeat("测", 1400)))
	var receipt bundleReceipt
	if err := json.Unmarshal(res.Data, &receipt); err != nil {
		t.Fatal(err)
	}
	rejectAction(t, app, "copy_sensitive", fmt.Sprintf(`{"id":%q,"field":"doc_number"}`, receipt.ID), "too_large")
}

// Pause after decryption, then lock before a result can leave the process.
type lockAfterRead struct {
	vault.SnapshotStore
	lock func() bool
}

func (s lockAfterRead) Load() ([]byte, uint64, bool, error) {
	raw, version, exists, err := s.SnapshotStore.Load()
	s.lock()
	return raw, version, exists, err
}

func TestBundleLockDuringRead(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	const pass = "test-read-guard"
	if err := app.enablePassphrase(pass); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"overview", "record", "copy_field", "copy_sensitive", "reveal_ordinary", "reveal_sensitive"} {
		t.Run(action, func(t *testing.T) {
			app.state.service = vault.NewService(lockAfterRead{app.state.store, app.lockNow})
			switch action {
			case "overview", "record":
				p := wire.UIQueryParams{Query: action}
				if action == "record" {
					p.Params = json.RawMessage(`{"id":"rec_inv"}`)
				}
				if res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: p}); err == nil || res != nil {
					t.Fatal("query returned data after lock")
				}
			case "copy_field":
				rejectAction(t, app, action, `{"id":"rec_phone","field":"phone"}`, "locked")
			case "copy_sensitive":
				rejectAction(t, app, action, `{"id":"rec_inv","field":"bank_account"}`, "locked")
			case "reveal_ordinary":
				rejectAction(t, app, action, `{"id":"rec_inv"}`, "locked")
			case "reveal_sensitive":
				rejectAction(t, app, action, `{"id":"rec_inv"}`, "locked")
			}
			if _, err := app.unlock(pass); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBundleRevealOrdinaryAndMyCard(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	open, _ := app.snapshot()
	owner, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	version, err := open.service.Save(vault.ActorOwnerUI, owner.Version, vault.Change{Record: &vault.Record{
		ID: "doc_id", SubjectID: "subj_self", TemplateID: "document",
		Fields: map[string]string{
			"doc_type": "居民身份证", "holder_name": "张三", "doc_number": "110101199001014444", "expiry_date": "2035-06-01",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// 1. scope: my_card returns L1/L2 plaintext and no sensitive_keys.
	cardRes := mustAction(t, app, "reveal_ordinary", `{"scope":"my_card"}`)
	var cardData revealResult
	if err := json.Unmarshal(cardRes.Data, &cardData); err != nil {
		t.Fatal(err)
	}
	if cardData.Scope != "my_card" || cardData.Version != version || cardData.Fields["name"] != "示例收件人" || cardData.Fields["gender"] != "male" || cardData.Fields["phone"] != "00012345678" || len(cardData.SensitiveKeys) != 0 {
		t.Fatalf("unexpected my_card reveal_ordinary: %+v", cardData)
	}

	// 2. Pure L2 record returns full plaintext with empty sensitive_keys.
	addrRes := mustAction(t, app, "reveal_ordinary", `{"id":"rec_addr"}`)
	var addrData revealResult
	if err := json.Unmarshal(addrRes.Data, &addrData); err != nil {
		t.Fatal(err)
	}
	if addrData.ID != "rec_addr" || addrData.Fields["recipient"] != "示例收件人" || addrData.Fields["detail"] != "示例路42号8楼" || len(addrData.SensitiveKeys) != 0 {
		t.Fatalf("unexpected address reveal_ordinary: %+v", addrData)
	}

	// 3. Mixed record with L3 strictly excludes L3 plaintext and reports sensitive_keys.
	docRes := mustAction(t, app, "reveal_ordinary", `{"id":"doc_id"}`)
	if strings.Contains(string(docRes.Data), "110101199001014444") {
		t.Fatalf("reveal_ordinary leaked L3 doc_number: %s", docRes.Data)
	}
	var docData revealResult
	if err := json.Unmarshal(docRes.Data, &docData); err != nil {
		t.Fatal(err)
	}
	if docData.Fields["doc_type"] != "居民身份证" || docData.Fields["holder_name"] != "张三" || docData.Fields["expiry_date"] != "2035-06-01" || !slices.Equal(docData.SensitiveKeys, []string{"doc_number"}) {
		t.Fatalf("unexpected doc reveal_ordinary: %+v", docData)
	}

	// 4. Raising an L2 field to L3 causes reveal_ordinary to immediately exclude it (on both records and my_card).
	version, err = open.service.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{RecordID: "doc_id", FieldKey: "holder_name", Level: vault.L3})
	if err != nil {
		t.Fatal(err)
	}
	version, err = open.service.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{RecordID: "rec_phone", FieldKey: "phone", Level: vault.L3})
	if err != nil {
		t.Fatal(err)
	}
	docRes = mustAction(t, app, "reveal_ordinary", `{"id":"doc_id"}`)
	if strings.Contains(string(docRes.Data), "张三") || strings.Contains(string(docRes.Data), "110101199001014444") {
		t.Fatalf("reveal_ordinary leaked upgraded L3 field: %s", docRes.Data)
	}
	docData = revealResult{}
	if err := json.Unmarshal(docRes.Data, &docData); err != nil || !slices.Equal(docData.SensitiveKeys, []string{"holder_name", "doc_number"}) {
		t.Fatalf("expected holder_name and doc_number in sensitive_keys: %+v, err=%v", docData, err)
	}

	cardRes = mustAction(t, app, "reveal_ordinary", `{"scope":"my_card"}`)
	if strings.Contains(string(cardRes.Data), "00012345678") {
		t.Fatalf("reveal_ordinary leaked upgraded L3 my_card phone: %s", cardRes.Data)
	}
	cardData = revealResult{}
	if err := json.Unmarshal(cardRes.Data, &cardData); err != nil || !slices.Equal(cardData.SensitiveKeys, []string{"phone"}) || cardData.Fields["name"] != "示例收件人" {
		t.Fatalf("unexpected my_card reveal_ordinary after L3 upgrade: %+v, err=%v", cardData, err)
	}

	// 5. reveal_sensitive supports scope: my_card to unlock upgraded L3 card fields.
	sensCardRes := mustAction(t, app, "reveal_sensitive", `{"scope":"my_card"}`)
	var sensCardData revealResult
	if err := json.Unmarshal(sensCardRes.Data, &sensCardData); err != nil || sensCardData.Fields["phone"] != "00012345678" || sensCardData.Fields["name"] != "示例收件人" {
		t.Fatalf("unexpected my_card reveal_sensitive: %+v, err=%v", sensCardData, err)
	}

	// 6. Invalid parameters and untrusted devices are rejected.
	for _, bad := range []string{`{}`, `{"scope":"other"}`, `{"id":"doc_id","scope":"my_card"}`, `{"id":"doc_id","viewer_device_id":"dev_0123456789ab"}`} {
		rejectAction(t, app, "reveal_ordinary", bad, "invalid")
	}
	rejectAction(t, app, "reveal_ordinary", `{"id":"missing"}`, "not_found")
	if res, err := runAction(t, app, "reveal_ordinary", `{"id":"doc_id"}`, ""); res != nil || err == nil {
		t.Fatal("reveal_ordinary allowed empty device")
	}
	if res, err := runAction(t, app, "reveal_ordinary", `{"scope":"my_card"}`, "bad-device"); res != nil || err == nil {
		t.Fatal("reveal_ordinary allowed invalid device")
	}
}

func TestBundleOverviewLocaleAndClearTitles(t *testing.T) {
	app := testBundle(t, nil)
	for _, tc := range []struct{ input, want string }{
		{"zh-Hans", "zh-Hans"},
		{"zh-CN", "zh-Hans"},
		{"ja", "ja"},
		{"ja-JP", "ja"},
		{"en", "en"},
		{"en-US", "en"},
	} {
		res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "overview", Params: json.RawMessage(`{}`), Locale: tc.input, ViewerDeviceID: testDeviceID}})
		if err != nil {
			t.Fatalf("locale %q: %v", tc.input, err)
		}
		var o bundleOverview
		if err := json.Unmarshal(res.Data, &o); err != nil || o.Locale != tc.want {
			t.Fatalf("locale %q: got %q, want %q", tc.input, o.Locale, tc.want)
		}
	}
	mustAction(t, app, "save_record", `{"version":0,"template_id":"document","fields":{"doc_type":"居民身份证","doc_number":"110101199001014444"}}`)
	mustAction(t, app, "save_record", `{"version":1,"template_id":"document","fields":{"doc_type":"护照","doc_number":"E12345678"}}`)
	mustAction(t, app, "save_record", `{"version":2,"template_id":"bank_card","fields":{"bank":"招商银行","card_type":"储蓄卡","card_number":"6225880100004321"}}`)
	var o bundleOverview
	if err := json.Unmarshal([]byte(queryData(t, app, "overview", "{}")), &o); err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]bundleSummary{}
	for _, r := range o.Records {
		byTitle[r.Title] = r
	}
	if byTitle["居民身份证"].Preview != "****4444" || byTitle["护照"].Preview != "****5678" || byTitle["招商银行 · 储蓄卡"].Preview != "****4321" {
		t.Fatalf("unexpected overview titles/previews: %+v", o.Records)
	}
}

func TestBundleCustomTypes(t *testing.T) {
	app := testBundle(t, nil)
	const fields = `"fields":[{"key":"name","label":"Device","widget":"text","default_sensitivity":1},{"key":"plan","label":"Plan","widget":"select","options":["A","B"]},{"key":"ends","label":"Ends","widget":"date","expiry_alert":true},{"key":"serial","label":"Serial","widget":"number","default_sensitivity":3}]`
	rejectAction(t, app, "save_custom_type", `{"version":0,"name":"Device","extra":true,`+fields+`}`, "invalid")
	res := mustAction(t, app, "save_custom_type", `{"version":0,"name":"Warranty","icon":"cpu",`+fields+`}`)
	var ct bundleReceipt
	if err := json.Unmarshal(res.Data, &ct); err != nil || !strings.HasPrefix(ct.ID, "ct_") || ct.Version != 1 || !slices.Contains(ct.Invalidate, "overview") {
		t.Fatalf("create receipt: %s", res.Data)
	}
	update := fmt.Sprintf(`{"version":1,"id":%q,"name":"Coverage","description":"Home devices","icon":"cpu",%s}`, ct.ID, fields)
	mustAction(t, app, "save_custom_type", update)
	rejectAction(t, app, "save_custom_type", update, "conflict")
	create := fmt.Sprintf(`{"version":2,"template_id":%q,"fields":{"name":"Router","plan":"A","serial":"XYZ123456789"}}`, ct.ID)
	res = mustAction(t, app, "save_record", create)
	var rec bundleReceipt
	if err := json.Unmarshal(res.Data, &rec); err != nil {
		t.Fatal(err)
	}
	raw := queryData(t, app, "overview", "{}")
	var o bundleOverview
	if err := json.Unmarshal([]byte(raw), &o); err != nil || len(o.CustomTypes) != 1 || o.CustomTypes[0].Name != "Coverage" || len(o.Templates) != 14 || o.Counts[ct.ID] != 1 || strings.Contains(raw, "XYZ123456789") {
		t.Fatal("invalid overview", err)
	}
	found := map[string]map[string]bundleFieldSpec{}
	for _, tmpl := range o.Templates {
		if tmpl.Label == "" || tmpl.Label == tmpl.ID {
			t.Errorf("unlocalized template %s", tmpl.ID)
		}
		if tmpl.ID == ct.ID && (!tmpl.Custom || tmpl.Icon != "cpu" || tmpl.Label != "Coverage" || tmpl.Description != "Home devices") {
			t.Fatalf("metadata: %+v", tmpl)
		}
		found[tmpl.ID] = map[string]bundleFieldSpec{}
		for _, f := range tmpl.Fields {
			if f.Widget == "" || f.Label == f.Key {
				t.Fatalf("missing metadata: %s.%s", tmpl.ID, f.Key)
			}
			found[tmpl.ID][f.Key] = f
		}
	}
	plan := found[ct.ID]["plan"]
	if plan.Widget != "select" || plan.DefaultLevel != vault.L2 || !slices.Equal(plan.Options, []string{"A", "B"}) || found[ct.ID]["name"].Label != "Device" || !found[ct.ID]["ends"].ExpiryAlert {
		t.Fatal("custom widgets")
	}
	if !found["vehicle"]["inspection_expiry"].ExpiryAlert || !found["vehicle"]["insurance_expiry"].ExpiryAlert || found["insurance"]["effective_date"].ExpiryAlert || found["insurance"]["claim_phone"].Widget != "phone" || found["membership"]["note"].Widget != "textarea" || found["document"]["expiry_date"].Widget != "date" {
		t.Fatal("built-in widgets")
	}
	detail := queryData(t, app, "record", fmt.Sprintf(`{"id":%q}`, rec.ID))
	if !strings.Contains(detail, `"label":"Device"`) || strings.Contains(detail, "XYZ123456789") {
		t.Fatalf("custom labels or masking: %s", detail)
	}
	rejectAction(t, app, "delete_custom_type", fmt.Sprintf(`{"id":%q,"version":3}`, ct.ID), "in_use")
	mustAction(t, app, "delete_record", fmt.Sprintf(`{"id":%q,"version":3}`, rec.ID))
	mustAction(t, app, "delete_custom_type", fmt.Sprintf(`{"id":%q,"version":4}`, ct.ID))
	if strings.Contains(queryData(t, app, "overview", "{}"), ct.ID) {
		t.Fatal("deleted type still visible")
	}
}
