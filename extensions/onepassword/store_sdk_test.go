package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/1password/onepassword-sdk-go"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testSeed      = "JBSWY3DPEHPK3PXP"
	testURI       = "otpauth://totp/Example?secret=" + testSeed + "&issuer=Example"
	testCode      = "654321"
	privateMarker = "synthetic-private-content"
)

// Return independent slices, as the SDK does for each decoded item. Keep the
// mutation response separate from the live OTP details computed by Get.
type memoryStoreAPI struct {
	item                       op.Item
	gets, creates, puts, lists int
	listErr, getErr, writeErr  error
	readback                   func(*op.Item)
	borrowed                   []op.ItemField
}

func cloneStoreItem(it op.Item) op.Item {
	it.Fields = slices.Clone(it.Fields)
	it.Sections = slices.Clone(it.Sections)
	it.Tags = slices.Clone(it.Tags)
	it.Websites = slices.Clone(it.Websites)
	return it
}

func (m *memoryStoreAPI) listVaults(context.Context) ([]op.VaultOverview, error) {
	return []op.VaultOverview{{ID: fixVault, Title: "Example"}}, m.listErr
}

func (m *memoryStoreAPI) listItems(context.Context, string) ([]op.ItemOverview, error) {
	m.lists++
	it := m.item
	if it.ID == "" {
		return nil, nil
	}
	return []op.ItemOverview{{ID: it.ID, VaultID: it.VaultID, Title: it.Title, Tags: it.Tags, Category: it.Category}}, nil
}

func (m *memoryStoreAPI) getItem(_ context.Context, vault, id string) (op.Item, error) {
	m.gets++
	if m.getErr != nil {
		return op.Item{}, m.getErr
	}
	if vault != m.item.VaultID || id != m.item.ID {
		return op.Item{}, errors.New("item not found")
	}
	it := cloneStoreItem(m.item)
	for i, f := range it.Fields {
		if f.FieldType == op.ItemFieldTypeTOTP {
			code := testCode
			details := op.NewItemFieldDetailsTypeVariantOTP(&op.OTPFieldDetails{Code: &code})
			it.Fields[i].Details = &details
		}
	}
	if m.readback != nil {
		m.readback(&it)
	}
	return it, nil
}

func (m *memoryStoreAPI) resolve(_ context.Context, ref string) (string, error) {
	r, ok := parseReference(ref)
	if ok && r.vault == m.item.VaultID && r.item == m.item.ID {
		if r.field == noteFieldID {
			return m.item.Notes, nil
		}
		for _, f := range m.item.Fields {
			if f.ID == r.field {
				return f.Value, nil
			}
		}
	}
	return "", errors.New("field not found")
}

func (m *memoryStoreAPI) createItem(_ context.Context, p op.ItemCreateParams) (op.Item, error) {
	m.creates++
	it := op.Item{ID: fixItem, Title: p.Title, VaultID: p.VaultID, Fields: p.Fields, Tags: p.Tags,
		Category: p.Category, Sections: p.Sections, Websites: p.Websites}
	if p.Notes != nil {
		it.Notes = *p.Notes
	}
	return m.save(it)
}

func (m *memoryStoreAPI) putItem(_ context.Context, it op.Item) (op.Item, error) {
	m.puts++
	if it.Version != m.item.Version {
		return op.Item{}, errors.New("version mismatch")
	}
	return m.save(it)
}

func (m *memoryStoreAPI) save(it op.Item) (op.Item, error) {
	m.borrowed = it.Fields
	if m.writeErr != nil {
		return op.Item{}, m.writeErr
	}
	it.Version++
	m.item = cloneStoreItem(it)
	return cloneStoreItem(it), nil
}

func accountApp(t *testing.T, api *memoryStoreAPI) *app {
	t.Helper()
	a := newApp(func(context.Context, string) (opAPI, error) { return api, nil })
	a.token = testToken
	a.validate = func(context.Context, string) error { return nil }
	a.nodes = func(context.Context, string, string, any, any) error {
		t.Fatal("token mode called the desktop backend")
		return nil
	}
	return a
}

func accountCall(t *testing.T, a *app, in wire.SecretStoreParams) (wire.SecretStoreResult, error) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.secrets(t.Context(), "store", raw)
	if err != nil {
		checkStorePublic(t, []byte(err.Error()))
		return wire.SecretStoreResult{}, err
	}
	out := got.(wire.SecretStoreResult)
	if in.Phase != "prepare" {
		b, _ := json.Marshal(out)
		checkStorePublic(t, b)
	}
	return out, nil
}

func checkStorePublic(t *testing.T, b []byte) {
	t.Helper()
	for _, marker := range []string{privateMarker, testSeed, testCode, testToken, "otpauth://"} {
		if bytes.Contains(b, []byte(marker)) {
			t.Fatal("private content escaped the storage boundary")
		}
	}
}

func prepareAccount(t *testing.T, a *app, target wire.SecretStoreTarget, values ...storeValue) wire.SecretStoreParams {
	t.Helper()
	in := wire.SecretStoreParams{Contribution: providerID, Machine: "source", Session: "writer", Target: target, Phase: "describe"}
	desc, err := accountCall(t, a, in)
	if err != nil || desc.Target.Vault != fixVault || desc.VaultName != "Example" || desc.Key != "" || desc.KeyID != "" {
		t.Fatal("invalid approval description")
	}
	// The manager sends prepare only after explicitly approving this canonical target.
	in.Target, in.Phase = desc.Target, "prepare"
	key, err := accountCall(t, a, in)
	if err != nil || key.KeyID == "" || key.Key == "" {
		t.Fatal("missing recipient key")
	}
	in.Phase, in.KeyID, in.Sealed = "commit", key.KeyID, storeSeal(t, key, values)
	return in
}

func TestServiceStoreCreateReadAndRestore(t *testing.T) {
	api := &memoryStoreAPI{}
	a := accountApp(t, api)
	slot := &memoryMetadata{}
	source := metadataSource("", testToken)
	restoreMetadata(t, a, slot, source)
	if items, err := a.listItems(t.Context(), fixVault); err != nil || len(items) != 0 {
		t.Fatal("could not warm the empty index")
	}
	target := wire.SecretStoreTarget{Operation: "create", Vault: "example", Title: "Example login", Category: "LOGIN",
		Fields: []wire.SecretStoreField{
			{Name: "username", Type: "STRING"}, {Name: "password", Type: "CONCEALED"},
			{Name: "notesPlain", Type: "STRING"}, {Name: "add_tag.demo", Type: "STRING"},
			{Name: "first", Type: "OTP"}, {Name: "second", Type: "OTP"},
		}}
	in := prepareAccount(t, a, target,
		storeValue{"username", []byte(privateMarker + "-user")}, storeValue{"password", []byte(privateMarker + "-pass")},
		storeValue{"notesPlain", []byte(privateMarker + "-note")}, storeValue{"add_tag.demo", []byte(privateMarker + "-field")},
		storeValue{"first", []byte("jbsw y3dp-ehpk 3pxp==")}, storeValue{"second", []byte(testURI)})
	if api.creates != 0 || api.gets != 0 {
		t.Fatal("approval preparation performed an unexpected operation")
	}
	out, err := accountCall(t, a, in)
	if err != nil || api.creates != 1 || api.gets != 1 || len(out.References) != 6 {
		t.Fatal("create or live OTP readback failed")
	}
	it := api.item
	if it.Category != op.ItemCategoryLogin || it.Notes != privateMarker+"-note" || !slices.Equal(it.Tags, []string{"demo"}) ||
		len(it.Fields) != 5 || it.Fields[0].ID != "username" || it.Fields[0].FieldType != op.ItemFieldTypeText ||
		it.Fields[1].ID != "password" || it.Fields[1].FieldType != op.ItemFieldTypeConcealed ||
		it.Fields[2].Value != privateMarker+"-field" || it.Fields[3].Value != "otpauth://totp/Example%20login?secret="+testSeed ||
		it.Fields[4].Value != testURI {
		t.Fatal("incorrect native field mapping")
	}
	for _, f := range api.borrowed {
		if f.Value != "" || f.Details != nil {
			t.Fatal("SDK input retained a secret")
		}
	}
	for _, name := range []string{"first", "second"} {
		if !strings.HasPrefix(out.References[name], "op://"+fixVault+"/"+fixItem+"/TOTP_") {
			t.Fatal("missing native OTP reference")
		}
	}
	for name, suffix := range map[string]string{"username": "-user", "password": "-pass", "notesPlain": "-note", "add_tag.demo": "-field"} {
		if got, err := a.resolve(t.Context(), out.References[name]); err != nil || got != privateMarker+suffix {
			t.Fatal("returned reference did not resolve")
		}
	}
	if _, err := accountCall(t, a, in); err == nil || api.creates != 1 {
		t.Fatal("replayed creation")
	}
	search := callTool(t, a, "onepassword_search", `{"tag":"demo"}`)
	if !strings.Contains(search, target.Title) || api.lists != 1 {
		t.Fatal("new item missing from warm search index")
	}
	checkStorePublic(t, []byte(search))
	checkStorePublic(t, slot.bytes())
	b := accountApp(t, api)
	restoreMetadata(t, b, slot, source)
	text := callTool(t, b, "onepassword_item", `{"vault":"Example","item":"Example login"}`)
	checkStorePublic(t, []byte(text))
	if !strings.Contains(text, "version 1") || !strings.Contains(text, "one-time password") || api.gets != 1 || api.lists != 1 {
		t.Fatal("saved item metadata was stale after restart")
	}
}

func accountEdit() wire.SecretStoreTarget {
	return wire.SecretStoreTarget{Operation: "edit", Vault: fixVault, Item: fixItem,
		Fields: []wire.SecretStoreField{{Name: "password", Type: "CONCEALED"}}}
}

func existingLogin() op.Item {
	section := "extra"
	return op.Item{ID: fixItem, VaultID: fixVault, Title: "Example login", Category: op.ItemCategoryLogin, Version: 7,
		Tags: []string{"original"}, Notes: privateMarker + "-original", Websites: []op.Website{{URL: "https://example.org"}},
		Sections: []op.ItemSection{{ID: section, Title: "Backup"}},
		Fields: []op.ItemField{
			{ID: "password", Title: "password", FieldType: op.ItemFieldTypeConcealed, Value: privateMarker + "-old"},
			{ID: "custom", Title: "password", FieldType: op.ItemFieldTypeConcealed, Value: "duplicate"},
			{ID: "seed", Title: "token", FieldType: op.ItemFieldTypeConcealed, Value: testSeed},
			{ID: "keep", Title: "other", FieldType: op.ItemFieldTypeText, Value: privateMarker + "-keep", SectionID: &section},
		}}
}

func TestServiceStoreEditPreservesLiveItemAndVersion(t *testing.T) {
	api := &memoryStoreAPI{item: existingLogin()}
	a := accountApp(t, api)
	slot := &memoryMetadata{}
	restoreMetadata(t, a, slot, metadataSource("", testToken))
	old, err := a.getItem(t.Context(), fixVault, fixItem)
	if err != nil || old.Version != 7 {
		t.Fatal("could not warm detail cache")
	}
	target := accountEdit()
	target.Fields = append(target.Fields, wire.SecretStoreField{Name: "custom", Delete: true},
		wire.SecretStoreField{Name: "token", Type: "OTP", KeepValue: true}, wire.SecretStoreField{Name: "added", Type: "STRING"})
	in := prepareAccount(t, a, target, storeValue{"password", []byte(privateMarker + "-new")}, storeValue{"added", []byte(privateMarker + "-added")})
	// A different client made an unrelated change while the card was open.
	api.item.Version++
	api.item.Notes = privateMarker + "-latest"
	out, err := accountCall(t, a, in)
	if err != nil || api.puts != 1 || api.creates != 0 || len(out.References) != 3 || out.References["custom"] != "" {
		t.Fatal("incremental edit failed")
	}
	it := api.item
	if it.Version != 9 || it.Notes != privateMarker+"-latest" || len(it.Fields) != 4 || it.Fields[0].Value != privateMarker+"-new" ||
		it.Fields[1].FieldType != op.ItemFieldTypeTOTP || !hasNativeOTPPrefix(it.Fields[1].ID) ||
		it.Fields[2].Value != privateMarker+"-keep" || it.Fields[2].SectionID == nil || len(it.Sections) != 1 ||
		it.Fields[3].Value != privateMarker+"-added" || len(it.Tags) != 1 || len(it.Websites) != 1 {
		t.Fatal("edit lost data or used a stale version")
	}
	gets := api.gets
	d, err := a.getItem(t.Context(), fixVault, fixItem)
	if err != nil || d.Version != 9 || api.gets != gets || d.Fields[1].Type != string(op.ItemFieldTypeTOTP) {
		t.Fatal("edit did not immediately replace cached item detail")
	}
	checkStorePublic(t, slot.bytes())
	target.Fields = []wire.SecretStoreField{{Name: "token", Type: "CONCEALED", KeepValue: true}, {Name: "notesPlain", Delete: true}}
	in = prepareAccount(t, a, target)
	if _, err := accountCall(t, a, in); err != nil || api.item.Notes != "" || hasNativeOTPPrefix(api.item.Fields[1].ID) || api.item.Fields[1].Details != nil {
		t.Fatal("value-free edit retained stale OTP state or notes")
	}
}

func TestServiceStoreFixedErrorsAndNoRetry(t *testing.T) {
	for _, tc := range []struct{ name, phase, message, code string }{
		{"read-only", "create", "vault is read-only", codeRefused},
		{"permission", "edit", "you don't have the right permissions to execute this argument", codeRefused},
		{"forbidden", "list", "forbidden", codeRefused},
		{"missing-vault", "list", "vault not found", codeNotFound},
		{"missing-item", "get", "item does not exist", codeNotFound},
		{"missing-status", "list", "status 404", codeNotFound},
		{"missing-http", "list", "HTTP 404", codeNotFound},
		{"transport", "create", "connection reset on port 54040", codeFailed},
		{"unauthorized", "create", "status 401: not authorized", codeNotSignedIn},
		{"invalid-token", "connect", "access denied: invalid service account token", codeNotSignedIn},
		{"expired", "connect", "invalid service account token", codeNotSignedIn},
		{"rate", "create", "rate limit exceeded", codeRateLimited},
		{"conflict", "edit", "version mismatch", codeRefused},
		{"conflict-status", "edit", "status 409", codeRefused},
		{"unknown", "create", "upstream diagnostic", codeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(prev)
			api := &memoryStoreAPI{}
			a := accountApp(t, api)
			fault := &ext.Error{Code: codeRefused, Message: tc.message + " " + privateMarker, Data: json.RawMessage(`"synthetic-private-content"`)}
			in := wire.SecretStoreParams{Phase: "describe", Target: storeTarget(), Machine: "source", Session: "writer"}
			writes := 0
			slot := &memoryMetadata{}
			restoreMetadata(t, a, slot, metadataSource("", testToken))
			switch tc.phase {
			case "connect":
				a.connect = func(context.Context, string) (opAPI, error) { return nil, errors.New(fault.Message) }
			case "list":
				api.listErr = fault
			case "get":
				in.Target = accountEdit()
				api.getErr = fault
			case "edit":
				api.item = existingLogin()
				in = prepareAccount(t, a, accountEdit(), storeValue{"password", []byte(privateMarker)})
				api.writeErr, writes = fault, 1
			case "create":
				in = prepareAccount(t, a, storeTarget(), storeValue{"credential", []byte(privateMarker)})
				api.writeErr, writes = fault, 1
			}
			if writes != 0 {
				if _, err := a.listItems(t.Context(), fixVault); err != nil || len(a.meta.items) == 0 || len(slot.bytes()) == 0 {
					t.Fatal("could not warm the in-memory and sealed indexes")
				}
			}
			_, err := accountCall(t, a, in)
			var e *ext.Error
			if !errors.As(err, &e) || e.Code != tc.code || len(e.Data) != 0 || api.creates+api.puts != writes {
				t.Fatal("unexpected error classification or write count")
			}
			if tc.code == codeFailed || tc.name == "conflict" || tc.name == "conflict-status" {
				if len(a.meta.items) != 0 || len(slot.bytes()) != 0 {
					t.Fatal("uncertain or conflicting write left stale metadata")
				}
			}
			if tc.code == codeNotSignedIn && a.status()["state"] != codeNotSignedIn {
				t.Fatal("authentication failure did not update connection status")
			}
			if tc.code == codeRateLimited && a.status()["error"] != e.Message {
				t.Fatal("rate limit status duplicated or changed the provider message")
			}
			if tc.name == "permission" || tc.name == "read-only" {
				if !strings.Contains(e.Message, "Read & Write") {
					t.Fatal("missing vault access guidance")
				}
			}
			if writes != 0 {
				if _, err := accountCall(t, a, in); err == nil || api.creates+api.puts != 1 {
					t.Fatal("failed write was replayed")
				}
			}
			b, _ := json.Marshal(a.status())
			checkStorePublic(t, b)
			checkStorePublic(t, logs.Bytes())
			checkStorePublic(t, []byte(a.lastErr.Error()))
		})
	}
	api := &memoryStoreAPI{}
	a := accountApp(t, api)
	in := wire.SecretStoreParams{Phase: "describe", Target: storeTarget(), Machine: "source", Session: "writer"}
	in.Target.Vault = "Missing"
	if _, err := accountCall(t, a, in); opCode(err) != codeNotFound || api.creates != 0 {
		t.Fatal("missing vault accepted")
	}
}

func TestServiceStoreRejectsUnsafeEdits(t *testing.T) {
	for _, fault := range []string{"title", "vault", "item", "version", "passkey", "unsupported", "attachment", "document", "named", "unknown", "ambiguous", "alias", "missing"} {
		t.Run(fault, func(t *testing.T) {
			api := &memoryStoreAPI{item: existingLogin()}
			a := accountApp(t, api)
			target := accountEdit()
			switch fault {
			case "named", "unknown":
				target.Fields[0].Name = "keep"
			case "ambiguous":
				target.Fields = []wire.SecretStoreField{{Name: "password", Delete: true}}
			case "alias":
				target.Fields = []wire.SecretStoreField{{Name: "seed", Type: "STRING", KeepValue: true}, {Name: "token", Type: "STRING", KeepValue: true}}
			case "missing":
				target.Fields = []wire.SecretStoreField{{Name: "absent", Delete: true}}
			}
			var vals []storeValue
			if f := target.Fields[0]; !f.Delete && !f.KeepValue {
				vals = append(vals, storeValue{f.Name, []byte(privateMarker)})
			}
			in := prepareAccount(t, a, target, vals...)
			switch fault {
			case "title":
				if _, err := a.getItem(t.Context(), fixVault, fixItem); err != nil {
					t.Fatal("could not warm the original title")
				}
				api.item.Title = "Renamed"
			case "item":
				api.item.ID = fixVault
			case "vault":
				api.item.VaultID = fixItem
			case "version":
				api.item.Version = 0
			case "passkey":
				api.item.Fields[1].FieldType = "Passkey"
			case "unsupported":
				api.item.Fields[1].FieldType = op.ItemFieldTypeUnsupported
			case "attachment":
				api.item.Files = []op.ItemFile{{}}
			case "document":
				api.item.Document = &op.FileAttributes{}
			case "unknown":
				api.item.Sections = nil
			}
			if _, err := accountCall(t, a, in); err == nil || api.puts != 0 {
				t.Fatal("unsafe edit reached Put")
			}
			if fault == "title" {
				if d, err := a.getItem(t.Context(), fixVault, fixItem); err != nil || d.Title != api.item.Title {
					t.Fatal("title conflict left the old item in the cache")
				}
			}
		})
	}
}

func TestServiceStoreOTPReadbackAndUncertainResults(t *testing.T) {
	for _, fault := range []string{"concealed", "wrong-id", "empty-code", "missing-details", "wrong-value", "read-error", "stale-version", "invalid-input"} {
		t.Run(fault, func(t *testing.T) {
			api := &memoryStoreAPI{}
			a := accountApp(t, api)
			slot := &memoryMetadata{}
			restoreMetadata(t, a, slot, metadataSource("", testToken))
			if _, err := a.listItems(t.Context(), fixVault); err != nil {
				t.Fatal(err)
			}
			target := storeTarget()
			target.Fields = []wire.SecretStoreField{{Name: "token", Type: "OTP"}}
			value := testURI
			if fault == "invalid-input" {
				value = "invalid!"
			}
			in := prepareAccount(t, a, target, storeValue{"token", []byte(value)})
			api.readback = func(it *op.Item) {
				f := &it.Fields[0]
				switch fault {
				case "concealed":
					f.FieldType = op.ItemFieldTypeConcealed
				case "wrong-id":
					f.ID = "ordinary"
				case "empty-code":
					*f.Details.OTP().Code = " "
				case "missing-details":
					f.Details = nil
				case "wrong-value":
					f.Value = privateMarker
				case "stale-version":
					it.Version--
				}
			}
			if fault == "read-error" {
				api.getErr = errors.New(privateMarker)
			}
			if _, err := accountCall(t, a, in); opCode(err) != codeFailed {
				t.Fatal("unverified OTP write reported success")
			}
			if fault == "invalid-input" {
				if api.creates != 0 {
					t.Fatal("invalid OTP reached the SDK")
				}
			} else if api.creates != 1 || api.gets != 1 || len(slot.bytes()) != 0 || len(a.meta.items) != 0 {
				t.Fatal("uncertain write retried or left stale metadata")
			}
		})
	}
}

func TestServiceStoreEnvelopeOwnershipAndConsumption(t *testing.T) {
	for _, fault := range []string{"source", "session", "target", "invalid-target", "expired", "ciphertext", "name", "encoding", "reconfigured", "concurrent"} {
		t.Run(fault, func(t *testing.T) {
			api := &memoryStoreAPI{}
			a := accountApp(t, api)
			value := storeValue{"credential", []byte(privateMarker)}
			if fault == "name" {
				value.Name = "other"
			}
			if fault == "encoding" {
				value.Value = []byte{0xff}
			}
			in := prepareAccount(t, a, storeTarget(), value)
			original := in
			switch fault {
			case "source":
				in.Machine = "different"
			case "session":
				in.Session = "different"
			case "target":
				in.Target.Title = "Changed"
			case "invalid-target":
				in.Target.Vault = ""
			case "expired":
				k := a.storeKeys[in.KeyID]
				k.until = time.Now().Add(-time.Second)
				a.storeKeys[in.KeyID] = k
			case "ciphertext":
				in.Sealed = "broken"
			case "reconfigured":
				if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Secrets: map[string]string{tokenSecret: "different"}}}, nil); err != nil {
					t.Fatal(err)
				}
			case "concurrent":
				var wg sync.WaitGroup
				raw, _ := json.Marshal(in)
				for range 8 {
					wg.Go(func() { _, _ = a.store(t.Context(), raw) })
				}
				wg.Wait()
				if api.creates != 1 {
					t.Fatal("concurrent replay did not write exactly once")
				}
				return
			}
			if _, err := accountCall(t, a, in); err == nil || api.creates != 0 {
				t.Fatal("invalid commit wrote an item")
			}
			_, err := accountCall(t, a, original)
			if fault == "source" || fault == "session" {
				if err != nil || api.creates != 1 {
					t.Fatal("foreign attempt consumed an owner's key")
				}
			} else if err == nil || api.creates != 0 {
				t.Fatal("key survived an owner attempt or reconfiguration")
			}
		})
	}
}

type capturingRecipient struct {
	storeRecipient
	seen []byte
	err  error
}

func (c *capturingRecipient) writeStore(_ context.Context, _ wire.SecretStoreTarget, values []storeValue) (any, error) {
	c.seen = values[0].Value
	return nil, c.err
}

func TestStoreRecipientWipesBuffersOnReturn(t *testing.T) {
	for _, failure := range []error{nil, storeFailure()} {
		recipient := &capturingRecipient{err: failure}
		var keys map[string]storeKey
		in := wire.SecretStoreParams{Phase: "prepare", Machine: "source", Session: "writer", Target: storeTarget()}
		got, err := receiveStore(t.Context(), in, &keys, recipient)
		if err != nil {
			t.Fatal(err)
		}
		key := got.(wire.SecretStoreResult)
		in.Phase, in.KeyID = "commit", key.KeyID
		in.Sealed = storeSeal(t, key, []storeValue{{"credential", []byte(privateMarker)}})
		_, err = receiveStore(t.Context(), in, &keys, recipient)
		if err != failure || len(keys) != 0 || !bytes.Equal(recipient.seen, make([]byte, len(privateMarker))) {
			t.Fatal("recipient retained a key or plaintext bytes")
		}
	}
}

func TestStoreSelectedDesktopNeverFallsBack(t *testing.T) {
	for _, token := range []string{"", testToken} {
		a := newApp(func(context.Context, string) (opAPI, error) {
			t.Fatal("desktop storage opened the SDK")
			return nil, storeFailure()
		})
		a.machine, a.token = "desktop", token
		n := authorizedStoreTestNode(&nodeApp{})
		n.write = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
			checkStorePublic(t, []byte(strings.Join(args, " ")))
			var item map[string]any
			if json.Unmarshal(stdin, &item) != nil || !bytes.Contains(stdin, []byte(privateMarker)) {
				t.Fatal("missing desktop stdin template")
			}
			item["id"] = fixItem
			return json.Marshal(item)
		}
		calls := 0
		a.nodes = func(ctx context.Context, machine, method string, params, out any) error {
			calls++
			if machine != "desktop" || method != "op.store" {
				t.Fatal("incorrect desktop route")
			}
			raw, _ := json.Marshal(params)
			checkStorePublic(t, raw)
			res, err := n.handle(ctx, "store", raw)
			if err == nil {
				*out.(*wire.SecretStoreResult) = res.(wire.SecretStoreResult)
			}
			return err
		}
		in := wire.SecretStoreParams{Phase: "prepare", Machine: "source", Session: "writer", Target: storeTarget()}
		key, err := accountCall(t, a, in)
		if err != nil {
			t.Fatal(err)
		}
		in.Phase, in.KeyID = "commit", key.KeyID
		in.Sealed = storeSeal(t, key, []storeValue{{"credential", []byte(privateMarker)}})
		before := a.metaGen
		out, err := accountCall(t, a, in)
		if err != nil || calls != 2 || a.metaGen == before || out.References["credential"] == "" {
			t.Fatal("desktop write or cache invalidation failed")
		}
		a.nodes = nil
		if _, err := accountCall(t, a, in); opCode(err) != "offline" {
			t.Fatal("unreachable desktop changed backends")
		}
	}
}

func TestServiceStoreCreateCategories(t *testing.T) {
	for category, want := range map[string]op.ItemCategory{
		"LOGIN": op.ItemCategoryLogin, "PASSWORD": op.ItemCategoryPassword,
		"SECURE_NOTE": op.ItemCategorySecureNote, "API_CREDENTIAL": op.ItemCategoryAPICredentials,
		"SERVER": op.ItemCategoryServer, "DATABASE": op.ItemCategoryDatabase,
	} {
		t.Run(category, func(t *testing.T) {
			api := &memoryStoreAPI{}
			a := accountApp(t, api)
			target := storeTarget()
			target.Category = category
			f := wire.SecretStoreField{Name: "password", Type: "CONCEALED"}
			if category == "SECURE_NOTE" {
				f = wire.SecretStoreField{Name: noteFieldID, Type: "STRING"}
			}
			target.Fields = []wire.SecretStoreField{f}
			in := prepareAccount(t, a, target, storeValue{f.Name, []byte(privateMarker)})
			out, err := accountCall(t, a, in)
			if err != nil || api.item.Category != want || api.item.VaultID != fixVault || api.creates != 1 || api.gets != 0 {
				t.Fatal("category or vault mapping failed")
			}
			if category == "SECURE_NOTE" {
				if api.item.Notes != privateMarker || len(api.item.Fields) != 0 || !strings.HasSuffix(out.References[f.Name], "/notesPlain") {
					t.Fatal("native note saved as a custom field")
				}
			} else if (category == "LOGIN" || category == "PASSWORD") && api.item.Fields[0].ID != "password" {
				t.Fatal("missing built-in password")
			}
		})
	}
}

func TestServiceStoreFailedSnapshotDoesNotRestoreOldData(t *testing.T) {
	api := &memoryStoreAPI{item: existingLogin()}
	a := accountApp(t, api)
	slot := &memoryMetadata{}
	restoreMetadata(t, a, slot, metadataSource("", testToken))
	if _, err := a.getItem(t.Context(), fixVault, fixItem); err != nil || len(slot.bytes()) == 0 {
		t.Fatal("missing initial snapshot")
	}
	in := prepareAccount(t, a, accountEdit(), storeValue{"password", []byte(privateMarker)})
	slot.saveErr = errors.New(privateMarker)
	if _, err := accountCall(t, a, in); opCode(err) != codeFailed || api.puts != 1 || len(slot.bytes()) != 0 {
		t.Fatal("failed snapshot left pre-write data or retried the write")
	}
	slot.saveErr = nil
	d, err := a.getItem(t.Context(), fixVault, fixItem)
	if err != nil || d.Version != 8 || api.puts != 1 {
		t.Fatal("next read did not retrieve the committed version")
	}
}

func TestServiceStoreRejectsUnsealedAndUnboundRequests(t *testing.T) {
	api := &memoryStoreAPI{}
	a := accountApp(t, api)
	in := wire.SecretStoreParams{Phase: "prepare", Target: storeTarget(), Machine: "source", Session: "writer"}
	for _, invalid := range []string{"unknown", "contribution", "machine", "session", "plain", "key", "sealed", "vault"} {
		bad := in
		switch invalid {
		case "unknown":
			bad.Phase = "write"
		case "contribution":
			bad.Contribution = "other"
		case "machine":
			bad.Machine = ""
		case "session":
			bad.Session = ""
		case "key":
			bad.KeyID = "unexpected"
		case "sealed":
			bad.Sealed = "unexpected"
		case "vault":
			bad.Target.Vault = "Example"
		}
		raw, _ := json.Marshal(bad)
		if invalid == "plain" {
			raw = append(raw[:len(raw)-1], []byte(`,"value":"synthetic-private-content"}`)...)
		}
		got, err := a.secrets(t.Context(), "store", raw)
		if err == nil || got != nil || len(a.storeKeys) != 0 || api.creates+api.puts != 0 {
			t.Fatal("invalid request issued a key or changed the vault")
		}
		checkStorePublic(t, []byte(err.Error()))
	}
}

func TestServiceStoreRefusesUnsafeApprovalTitles(t *testing.T) {
	for name, value := range map[string]string{
		"field":        privateMarker + "-old",
		"notes":        privateMarker + "-original",
		"token":        testToken,
		"token-prefix": testToken[:12],
		"token-suffix": testToken[len(testToken)-12:],
		"token-shape":  "ops_" + strings.Repeat("x", 24),
	} {
		t.Run(name, func(t *testing.T) {
			api := &memoryStoreAPI{item: existingLogin()}
			api.item.Title = "Example " + value
			a := accountApp(t, api)
			target, vault, err := a.describeStore(t.Context(), accountEdit())
			if opCode(err) != codeRefused || target.Title != "" || vault != "" || strings.Contains(err.Error(), value) {
				t.Fatal("unsafe title reached the approval description or error")
			}
		})
	}
}

func TestServiceStoreChecksEditabilityBeforeApproval(t *testing.T) {
	for name, change := range map[string]func(*op.Item){
		"attachment":  func(it *op.Item) { it.Files = []op.ItemFile{{}} },
		"document":    func(it *op.Item) { it.Document = &op.FileAttributes{} },
		"passkey":     func(it *op.Item) { it.Fields[0].FieldType = "Passkey" },
		"unsupported": func(it *op.Item) { it.Fields[0].FieldType = op.ItemFieldTypeUnsupported },
		"unversioned": func(it *op.Item) { it.Version = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			api := &memoryStoreAPI{item: existingLogin()}
			change(&api.item)
			a := accountApp(t, api)
			in := wire.SecretStoreParams{Phase: "describe", Machine: "source", Session: "writer", Target: accountEdit()}
			if _, err := accountCall(t, a, in); opCode(err) != codeRefused || api.gets != 1 || api.puts != 0 || len(a.storeKeys) != 0 {
				t.Fatal("uneditable item reached approval")
			}
		})
	}
}

func TestServiceStoreConfigurationAndRateLimitGates(t *testing.T) {
	in := wire.SecretStoreParams{Phase: "describe", Machine: "source", Session: "writer", Target: storeTarget()}
	a := newApp(func(context.Context, string) (opAPI, error) {
		t.Fatal("storage gate opened a client")
		return nil, storeFailure()
	})
	if _, err := accountCall(t, a, in); opCode(err) != codeRefused {
		t.Fatal("unconfigured storage was not refused")
	}
	a.token = testToken
	a.record(&op.RateLimitExceededError{})
	if _, err := accountCall(t, a, in); opCode(err) != codeRateLimited {
		t.Fatal("rate-limited storage did not short-circuit")
	}
}

func TestServiceStoreRejectsInvalidTagSuffix(t *testing.T) {
	for _, name := range []string{"add_tag.", "add_tag. demo"} {
		api := &memoryStoreAPI{}
		a := accountApp(t, api)
		target := storeTarget()
		target.Fields = []wire.SecretStoreField{{Name: name, Type: "STRING"}}
		in := prepareAccount(t, a, target, storeValue{name, []byte(privateMarker)})
		if _, err := accountCall(t, a, in); opCode(err) != codeFailed || api.creates != 0 {
			t.Fatal("invalid tag reached the SDK")
		}
	}
}
