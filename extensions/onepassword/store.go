package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	op "github.com/1password/onepassword-sdk-go"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type storeKey struct {
	priv             *ecdh.PrivateKey
	target           wire.SecretStoreTarget
	machine, session string
	until            time.Time
}
type storeValue struct {
	Name  string `json:"name"`
	Value []byte `json:"value"`
}

func storeFailure() error {
	return &ext.Error{Code: codeFailed, Message: "1Password storage failed; inspect item metadata before retrying"}
}

const authorizationRequiredMessage = "1Password CLI (op) needs authorization for this resident process; open Settings › Extensions › 1Password › Connection and click Check again to approve it on this computer (no desktop prompt was triggered)"

// authorizationRequiredData is the structured part of codeAuthorizationRequired. legacy_code keeps the previous
// store-gate classification available to older Hub callers; action names the explicit node method that recovers it.
type authorizationRequiredData struct {
	State      string `json:"state"`
	Reason     string `json:"reason"`
	LegacyCode string `json:"legacy_code"`
	Action     string `json:"action"`
}

func authorizationRequiredError(reason string) error {
	data, _ := json.Marshal(authorizationRequiredData{
		State:      authStateCold,
		Reason:     reason,
		LegacyCode: codeLocked,
		Action:     "op.authorize",
	})
	return &ext.Error{Code: codeAuthorizationRequired, Message: authorizationRequiredMessage, Data: data}
}

// storeError maps known non-secret error codes to fixed constant messages so raw op stderr (which could include a
// value) never leaves the write path, while callers still distinguish locked/not-authorized/offline/not-found failures.
func storeError(err error) error {
	if err == nil {
		return nil
	}
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case codeAuthorizationRequired:
			// Preserve the structured reason/legacy fields through both the node→hub and hub→manager crossings.
			return &ext.Error{Code: codeAuthorizationRequired, Message: authorizationRequiredMessage, Data: e.Data}
		case codeLocked:
			return &ext.Error{Code: codeLocked, Message: "1Password on the resident computer is locked or op is not authorized for this process yet; unlock 1Password and use Check again in Settings › Extensions › 1Password › Connection to authorize op before retrying (no desktop prompt was triggered)"}
		case codeNotSignedIn:
			return &ext.Error{Code: codeNotSignedIn, Message: "1Password CLI (op) is not signed in on the resident computer"}
		case codeMissing:
			return &ext.Error{Code: codeMissing, Message: "op (the 1Password CLI) is not installed on the resident computer"}
		case "offline":
			return &ext.Error{Code: "offline", Message: "the configured 1Password computer is offline"}
		case codeNotFound:
			return &ext.Error{Code: codeNotFound, Message: "the target 1Password vault or item was not found"}
		case codeRateLimited:
			return &ext.Error{Code: codeRateLimited, Message: "1Password rate limit reached; wait before retrying"}
		case codeRefused:
			return e
		}
	}
	return storeFailure()
}
func storeInfo(key string) []byte { return []byte("persona secret store v1\x00" + key) }
func storeRandom() string {
	var b [24]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic("random source unavailable")
	}
	return hex.EncodeToString(b[:])
}

// Native OTP fields require the CLI's TOTP_ identity as well as an otpauth URI.
// Retyping between ordinary and OTP fields replaces the ID in the same template slot; labels and sections stay intact.
func hasNativeOTPPrefix(id string) bool {
	return strings.HasPrefix(id, "TOTP_") && len(id) > len("TOTP_")
}

func storeFieldID(typ, existing string) string {
	if typ == "OTP" {
		if !hasNativeOTPPrefix(existing) {
			return "TOTP_" + storeRandom()[:26]
		}
		return existing
	}
	if existing == "" || hasNativeOTPPrefix(existing) {
		return storeRandom()[:26]
	}
	return existing
}

func storeOTPFailure() error {
	return &ext.Error{Code: codeFailed, Message: "1Password OTP write verification failed: expected native OTP type and a nonempty live totp code; inspect item metadata before retrying"}
}

func decodeStore(raw []byte, v any) error {
	if len(raw) > wire.SecretStoreSealedMost*2 {
		return storeFailure()
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return storeFailure()
	}
	return nil
}

func cleanBase32Secret(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ' ' || c == '\t' || c == '-' || c == '\r' || c == '\n' {
			continue
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		b.WriteByte(c)
	}
	s := strings.TrimRight(b.String(), "=")
	if s == "" {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '2' && c <= '7')) {
			return ""
		}
	}
	return s
}

// normalizeOTPValue accepts an otpauth:// URI or a raw base32 secret and returns the otpauth URI
// expected by 1Password CLI v2 native OTP fields.
func normalizeOTPValue(raw, itemTitle, fieldName string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", storeFailure()
	}
	if strings.HasPrefix(strings.ToLower(s), "otpauth://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", storeFailure()
		}
		kind := strings.ToLower(u.Host)
		if kind != "totp" && kind != "hotp" {
			return "", storeFailure()
		}
		secret := cleanBase32Secret(u.Query().Get("secret"))
		if secret == "" {
			return "", storeFailure()
		}
		decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
		defer clear(decoded)
		if err != nil || len(decoded) == 0 {
			return "", storeFailure()
		}
		if u.Scheme != "otpauth" {
			u.Scheme = "otpauth"
			return u.String(), nil
		}
		return s, nil
	}
	secret := cleanBase32Secret(s)
	if secret == "" {
		return "", storeFailure()
	}
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	defer clear(decoded)
	if err != nil || len(decoded) == 0 {
		return "", storeFailure()
	}
	label := strings.TrimSpace(itemTitle)
	if label == "" {
		label = strings.TrimSpace(fieldName)
	}
	if label == "" {
		label = "OTP"
	}
	return "otpauth://totp/" + url.PathEscape(label) + "?secret=" + secret, nil
}

func builtinFieldSpec(category, fieldName, fieldType string) (id, label, purpose, typ string, ok bool) {
	if fieldType == "OTP" {
		return "", "", "", "", false
	}
	if strings.EqualFold(category, "LOGIN") && strings.EqualFold(fieldName, "username") {
		return "username", "username", "USERNAME", "STRING", true
	}
	if (strings.EqualFold(category, "LOGIN") || strings.EqualFold(category, "PASSWORD")) && strings.EqualFold(fieldName, "password") {
		return "password", "password", "PASSWORD", "CONCEALED", true
	}
	return "", "", "", "", false
}

// A configured computer always wins. Only its process may open envelopes prepared there.
// In token mode the extension process itself is the HPKE recipient. The manager owns approval.
func (a *app) store(ctx context.Context, raw json.RawMessage) (any, error) {
	var in wire.SecretStoreParams
	if decodeStore(raw, &in) != nil || (in.Contribution != "" && in.Contribution != providerID) {
		return nil, storeFailure()
	}
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	a.mu.Lock()
	machine, call, configured := a.machine, a.nodes, a.token != ""
	a.mu.Unlock()
	if machine == "" {
		if !configured {
			return nil, &ext.Error{Code: codeRefused, Message: "1Password is not configured for storage"}
		}
		return receiveStore(ctx, in, &a.storeKeys, a)
	}
	if in.Target.Validate() != nil {
		return nil, storeFailure()
	}
	if call == nil {
		return nil, storeError(&ext.Error{Code: "offline"})
	}
	var out wire.SecretStoreResult
	if err := call(ctx, machine, "op.store", in, &out); err != nil {
		return nil, storeError(err)
	}
	if in.Phase == "commit" {
		if err := a.forgetMeta(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// storeNode runs with n.mu held, the same mutex/process as all existing op reads.
func (n *nodeApp) storeNode(ctx context.Context, raw json.RawMessage) (any, error) {
	var in wire.SecretStoreParams
	if decodeStore(raw, &in) != nil {
		return nil, storeFailure()
	}
	return receiveStore(ctx, in, &n.storeKeys, n)
}

type storeRecipient interface {
	describeStore(context.Context, wire.SecretStoreTarget) (wire.SecretStoreTarget, string, error)
	writeStore(context.Context, wire.SecretStoreTarget, []storeValue) (any, error)
}

// Both recipients hold their own mutex across consumption and the write. A foreign caller
// cannot burn a key. Every owner commit consumes it before target validation or decryption.
func receiveStore(ctx context.Context, in wire.SecretStoreParams, keys *map[string]storeKey, dst storeRecipient) (any, error) {
	if in.Machine == "" || in.Session == "" || (in.Phase != "commit" && in.Target.Validate() != nil) {
		return nil, storeFailure()
	}
	switch in.Phase {
	case "describe":
		if in.KeyID != "" || len(in.Sealed) != 0 {
			return nil, storeFailure()
		}
		t, vault, err := dst.describeStore(ctx, in.Target)
		return wire.SecretStoreResult{Target: t, VaultName: vault}, err
	case "prepare":
		if in.KeyID != "" || len(in.Sealed) != 0 || !opID.MatchString(in.Target.Vault) || (in.Target.Operation == "edit" && !opID.MatchString(in.Target.Item)) {
			return nil, storeFailure()
		}
		if *keys == nil {
			*keys = map[string]storeKey{}
		}
		for id, k := range *keys {
			if time.Now().After(k.until) {
				delete(*keys, id)
			}
		}
		if len(*keys) >= 128 {
			return nil, storeFailure()
		}
		priv, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, storeFailure()
		}
		id := storeRandom()
		(*keys)[id] = storeKey{priv, in.Target, in.Machine, in.Session, time.Now().Add(2 * time.Minute)}
		return wire.SecretStoreResult{Target: in.Target, Key: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), KeyID: id}, nil
	case "commit":
		k, ok := (*keys)[in.KeyID]
		if !ok || k.machine != in.Machine || k.session != in.Session {
			return nil, storeFailure()
		}
		delete(*keys, in.KeyID) // every owner attempt consumes it, including malformed ciphertext
		want, _ := json.Marshal(k.target)
		got, _ := json.Marshal(in.Target)
		if ctx.Err() != nil || time.Now().After(k.until) || !bytes.Equal(want, got) || len(in.Sealed) == 0 || len(in.Sealed) > wire.SecretStoreSealedMost {
			return nil, storeFailure()
		}
		sk, err := hpke.NewDHKEMPrivateKey(k.priv)
		if err != nil {
			return nil, storeFailure()
		}
		sealed, err := base64.StdEncoding.DecodeString(in.Sealed)
		if err != nil {
			return nil, storeFailure()
		}
		defer clear(sealed)
		plain, err := hpke.Open(sk, hpke.HKDFSHA256(), hpke.AES256GCM(), storeInfo(in.KeyID), sealed)
		if err != nil {
			return nil, storeFailure()
		}
		defer clear(plain)
		var vals []storeValue
		defer func() {
			for _, v := range vals {
				clear(v.Value)
			}
		}()
		var valueFields []wire.SecretStoreField
		for _, f := range k.target.Fields {
			if !f.Delete && !f.KeepValue {
				valueFields = append(valueFields, f)
			}
		}
		decodeErr := decodeStore(plain, &vals)
		clear(plain)
		if decodeErr != nil || len(vals) != len(valueFields) {
			return nil, storeFailure()
		}
		for i, v := range vals {
			if v.Name != valueFields[i].Name || len(v.Value) < 1 || len(v.Value) > wire.SecretStoreValueMost || !utf8.Valid(v.Value) || bytes.IndexByte(v.Value, 0) >= 0 {
				return nil, storeFailure()
			}
		}
		return dst.writeStore(ctx, k.target, vals)
	}
	return nil, storeFailure()
}

// checkStoreAuthorized is the write path's gate. A process that has never completed a real data command is cold
// even if `op whoami` would succeed on this CLI: the explicit op.authorize action (or a foreground data miss) must
// first establish the process lease. Such a cold process fails here without starting any op. Once a lease exists,
// the ordinary gate detects lock/idle/hard expiry as before. The caller holds n.mu.
func (n *nodeApp) checkStoreAuthorized(ctx context.Context) (err, cause error) {
	if !n.keepaliveBlocked && n.keepaliveStarted.IsZero() {
		n.setConnState(authStateCold)
		return &ext.Error{Code: codeLocked, Message: "1Password CLI (op) is not authorized for this process yet; no desktop prompt was triggered"},
			&ext.Error{Code: codeLocked, Message: "process not yet authorized"}
	}
	return n.checkAuthorized(ctx)
}

// storeGateError maps an authorization-gate failure for the write path. A process that never acquired a lease,
// or whose idle/hard window elapsed, gets authorization_required so the Hub can point at the explicit Check again
// action. A concrete sign-out, missing op or known lock keeps its existing code. The caller holds n.mu.
func (n *nodeApp) storeGateError(err, cause error) error {
	if n.keepaliveBlocked {
		switch n.keepaliveFailureCode {
		case codeMissing:
			return storeError(&ext.Error{Code: codeMissing, Message: "op is not installed"})
		case codeNotSignedIn:
			return storeError(&ext.Error{Code: codeNotSignedIn, Message: "op is not signed in"})
		}
	}
	if opCode(err) == codeMissing || opCode(cause) == codeMissing {
		return storeError(cause)
	}
	if n.keepaliveBlocked {
		return storeError(err)
	}
	if reason := n.coldLeaseReason(n.clock()); reason != "" {
		return authorizationRequiredError(reason)
	}
	return storeError(err)
}

func (n *nodeApp) describeStore(ctx context.Context, t wire.SecretStoreTarget) (wire.SecretStoreTarget, string, error) {
	// Never trigger an unattended desktop prompt during describe: verify desktop authorization first.
	if err, cause := n.checkStoreAuthorized(ctx); err != nil {
		gateErr := n.storeGateError(err, cause)
		log.Printf("op.store phase=describe authorized=false code=%s cause=%s state=%s prompt=none",
			opCode(gateErr), opCode(cause), n.connectionState())
		return t, "", gateErr
	}
	// When relying on the in-process lease (whoami unsupported), cap describe reads to quietOpTimeout so a newly
	// locked desktop app fails fast and invalidates the lease instead of stalling for the full opTimeout.
	if n.whoami == whoamiUnsupported {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, quietOpTimeout)
		defer cancel()
	}
	vaults, err := n.vaults(ctx)
	if err != nil {
		log.Printf("op.store phase=describe failed code=%s", opCode(err))
		return t, "", storeError(err)
	}
	v, ok := pick(vaults, t.Vault, func(v op.VaultOverview) (string, string) { return v.ID, v.Title })
	if !ok {
		return t, "", &ext.Error{Code: codeNotFound, Message: "the target 1Password vault was not found"}
	}
	t.Vault = v.ID
	if t.Operation == "edit" {
		if !opID.MatchString(t.Item) {
			return t, "", storeFailure()
		}
		it, err := n.item(ctx, t.Vault, t.Item)
		if err != nil {
			log.Printf("op.store phase=describe_item failed code=%s", opCode(err))
			return t, "", storeError(err)
		}
		t.Title = it.Title
	}
	return t, v.Title, nil
}

// Full templates stay inside the node. Raw JSON preserves unrelated fields, sections, URLs and version.
// Edits refuse items carrying passkeys or attachments because CLI JSON templates cannot safely preserve them.
func (n *nodeApp) writeStore(ctx context.Context, t wire.SecretStoreTarget, vals []storeValue) (any, error) {
	// Verify desktop authorization before running any op read/write so a lock or idle expiry during card approval
	// fails fast with codeLocked instead of triggering an unattended desktop prompt or waiting to time out.
	if n.run != nil {
		if err, cause := n.checkStoreAuthorized(ctx); err != nil {
			gateErr := n.storeGateError(err, cause)
			log.Printf("op.store phase=commit authorized=false code=%s cause=%s state=%s prompt=none",
				opCode(gateErr), opCode(cause), n.connectionState())
			return nil, gateErr
		}
		// When relying on the in-process lease (whoami unsupported), verify the desktop app is still unlocked with
		// a bounded read-only probe before mutating 1Password, so a lock during card approval fails fast without
		// stalling for opTimeout or risking an uncertain write.
		if n.whoami == whoamiUnsupported {
			c, cancel := context.WithTimeout(ctx, quietOpTimeout)
			out, err := n.execOp(c, "vault", "list", "--format", "json")
			clear(out)
			cancel()
			if err != nil {
				log.Printf("op.store phase=commit probe=vault_list failed code=%s", opCode(err))
				return nil, storeError(err)
			}
		}
	}
	item := map[string]json.RawMessage{}
	put := func(m map[string]json.RawMessage, k string, v any) { m[k], _ = json.Marshal(v) }
	var fields []map[string]json.RawMessage
	category := t.Category
	title := t.Title
	args := []string{"item", "create", "-", "--vault", t.Vault, "--format", "json", "--reveal"}
	if t.Operation == "edit" {
		raw, err := n.execOp(ctx, "item", "get", t.Item, "--vault", t.Vault, "--format", "json", "--reveal")
		if err != nil {
			return nil, storeError(err)
		}
		defer clear(raw)
		if json.Unmarshal(raw, &item) != nil {
			return nil, storeFailure()
		}
		var gotTitle, gotCategory, id string
		_ = json.Unmarshal(item["title"], &gotTitle)
		_ = json.Unmarshal(item["category"], &gotCategory)
		_ = json.Unmarshal(item["id"], &id)
		if gotTitle != t.Title || id != t.Item {
			return nil, &ext.Error{Code: "refused", Message: "The item changed before commit"}
		}
		title = gotTitle
		category = gotCategory
		for _, key := range []string{"passkeys", "files", "document"} {
			if b := bytes.TrimSpace(item[key]); len(b) > 0 && string(b) != "null" && string(b) != "[]" {
				return nil, &ext.Error{Code: "refused", Message: "Template writes cannot preserve this item's passkeys or attachments"}
			}
		}
		if json.Unmarshal(item["fields"], &fields) != nil {
			return nil, storeFailure()
		}
		for _, f := range fields {
			var ftype string
			_ = json.Unmarshal(f["type"], &ftype)
			if strings.EqualFold(ftype, "PASSKEY") {
				return nil, &ext.Error{Code: "refused", Message: "Template writes cannot preserve this item's passkeys or attachments"}
			}
		}
		args = []string{"item", "edit", t.Item, "--vault", t.Vault, "--format", "json", "--reveal"}
	} else {
		put(item, "title", t.Title)
		put(item, "category", t.Category)
		put(item, "vault", map[string]string{"id": t.Vault})
	}
	// Clear all owned encodings even on failure. Go strings/encoder copies remain subject to GC.
	defer func() {
		for _, b := range item {
			clear(b)
		}
		for _, f := range fields {
			for _, b := range f {
				clear(b)
			}
		}
	}()
	// The CLI may attach ordinary fields to an unnamed default section. That is not a
	// user-visible section (the metadata reader also treats it as unsectioned).
	var sections []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if raw := item["sections"]; len(raw) > 0 && json.Unmarshal(raw, &sections) != nil {
		return nil, storeFailure()
	}
	unnamed := map[string]bool{}
	for _, sec := range sections {
		if strings.TrimSpace(sec.Label) == "" {
			unnamed[sec.ID] = true
		}
	}
	checkSection := func(f map[string]json.RawMessage) error {
		if raw := bytes.TrimSpace(f["section"]); len(raw) > 0 && string(raw) != "null" {
			var section struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &section) != nil || (section.ID != "" && !unnamed[section.ID]) {
				return &ext.Error{Code: "refused", Message: "Named or unknown sections are not supported for storage yet"}
			}
		}
		return nil
	}

	// Process deletions first so removing a duplicate field in the same edit clears label ambiguity.
	var removedIDs []string
	for _, tf := range t.Fields {
		if !tf.Delete {
			continue
		}
		match := -1
		for j, f := range fields {
			var label, id string
			_ = json.Unmarshal(f["label"], &label)
			_ = json.Unmarshal(f["id"], &id)
			if label == tf.Name || id == tf.Name {
				if match >= 0 {
					return nil, storeFailure()
				}
				match = j
			}
		}
		if match < 0 {
			return nil, storeFailure()
		}
		if err := checkSection(fields[match]); err != nil {
			return nil, err
		}
		var delID string
		_ = json.Unmarshal(fields[match]["id"], &delID)
		if delID != "" {
			removedIDs = append(removedIDs, delID)
		}
		for _, b := range fields[match] {
			clear(b)
		}
		fields = append(fields[:match], fields[match+1:]...)
	}

	writtenID := map[string]string{}
	writtenPurpose := map[string]string{}
	valIdx := 0
	for _, tf := range t.Fields {
		if tf.Delete {
			continue
		}
		match := -1
		if bid, _, bpurpose, _, ok := builtinFieldSpec(category, tf.Name, tf.Type); ok {
			for j, f := range fields {
				var id, purpose string
				_ = json.Unmarshal(f["id"], &id)
				_ = json.Unmarshal(f["purpose"], &purpose)
				if id == bid || (bpurpose != "" && strings.EqualFold(purpose, bpurpose)) {
					if match >= 0 {
						return nil, storeFailure()
					}
					match = j
				}
			}
		}
		if match < 0 {
			for j, f := range fields {
				var label, id string
				_ = json.Unmarshal(f["label"], &label)
				_ = json.Unmarshal(f["id"], &id)
				if label == tf.Name || id == tf.Name {
					if match >= 0 {
						return nil, storeFailure()
					}
					match = j
				}
			}
		}
		if tf.KeepValue {
			if match < 0 {
				return nil, storeFailure()
			}
			f := fields[match]
			if err := checkSection(f); err != nil {
				return nil, err
			}
			var existing string
			if json.Unmarshal(f["value"], &existing) != nil || existing == "" {
				return nil, storeFailure()
			}
			nextVal := existing
			if tf.Type == "OTP" {
				norm, err := normalizeOTPValue(existing, title, tf.Name)
				if err != nil {
					return nil, err
				}
				nextVal = norm
				delete(f, "totp")
			}
			clear(f["value"])
			put(f, "value", nextVal)
			put(f, "type", tf.Type)
			var oldID string
			_ = json.Unmarshal(f["id"], &oldID)
			fid := storeFieldID(tf.Type, oldID)
			if fid != oldID {
				if oldID != "" {
					removedIDs = append(removedIDs, oldID)
				}
				delete(f, "totp")
				delete(f, "reference")
				put(f, "id", fid)
			}
			writtenID[tf.Name] = fid
			continue
		}
		if valIdx >= len(vals) {
			return nil, storeFailure()
		}
		v := vals[valIdx]
		valIdx++
		nextVal := string(v.Value)
		if tf.Type == "OTP" {
			norm, err := normalizeOTPValue(nextVal, title, tf.Name)
			if err != nil {
				return nil, err
			}
			nextVal = norm
		}
		if match < 0 {
			nf := map[string]json.RawMessage{}
			if bid, blabel, bpurpose, btype, ok := builtinFieldSpec(category, tf.Name, tf.Type); ok {
				put(nf, "id", bid)
				put(nf, "label", blabel)
				put(nf, "purpose", bpurpose)
				put(nf, "type", btype)
				writtenID[tf.Name] = bid
				writtenPurpose[tf.Name] = bpurpose
			} else {
				newID := storeFieldID(tf.Type, "")
				put(nf, "id", newID)
				put(nf, "label", tf.Name)
				put(nf, "type", tf.Type)
				writtenID[tf.Name] = newID
			}
			put(nf, "value", nextVal)
			fields = append(fields, nf)
			continue
		}
		f := fields[match]
		if err := checkSection(f); err != nil {
			return nil, err
		}
		var oldID, fpurpose string
		_ = json.Unmarshal(f["id"], &oldID)
		_ = json.Unmarshal(f["purpose"], &fpurpose)
		typ := tf.Type
		if bid, _, bpurpose, btype, ok := builtinFieldSpec(category, tf.Name, tf.Type); ok && (oldID == bid || strings.EqualFold(fpurpose, bpurpose)) {
			typ = btype
			writtenPurpose[tf.Name] = bpurpose
		}
		fid := storeFieldID(typ, oldID)
		if typ == "OTP" || fid != oldID {
			delete(f, "totp")
		}
		if fid != oldID {
			if oldID != "" {
				removedIDs = append(removedIDs, oldID)
			}
			delete(f, "reference")
			put(f, "id", fid)
		}
		clear(f["value"])
		put(f, "value", nextVal)
		put(f, "type", typ)
		writtenID[tf.Name] = fid
	}
	clear(item["fields"])
	put(item, "fields", fields)
	template, err := json.Marshal(item)
	if err != nil {
		return nil, storeFailure()
	}
	defer clear(template)
	run := n.write
	if run == nil {
		run = runOpInput
	}
	out, err := run(ctx, template, args...)
	if err != nil {
		n.noteAuthFailure(err)
		log.Printf("op.store phase=commit failed code=%s", opCode(err))
		return nil, storeError(err)
	}
	defer clear(out)
	n.noteAuthorization(n.clock())
	if n.whoami == whoamiUnknown && n.run != nil {
		n.probeWhoami(ctx)
	}
	var saved cliItem
	defer func() {
		for _, f := range saved.Fields {
			clear(f.Value)
		}
	}()
	if json.Unmarshal(out, &saved) != nil || !opID.MatchString(saved.ID) || saved.Vault.ID != t.Vault {
		return nil, storeFailure()
	}
	for _, delID := range removedIDs {
		for _, sf := range saved.Fields {
			if sf.ID == delID {
				return nil, storeFailure()
			}
		}
	}
	refs := map[string]string{}
	for _, f := range t.Fields {
		if f.Delete {
			continue
		}
		id := ""
		if wantID := writtenID[f.Name]; wantID != "" {
			for _, sf := range saved.Fields {
				if sf.ID == wantID {
					id = sf.ID
					break
				}
			}
		}
		if id == "" {
			if wantPurpose := writtenPurpose[f.Name]; wantPurpose != "" {
				for _, sf := range saved.Fields {
					if strings.EqualFold(sf.Purpose, wantPurpose) {
						if id != "" {
							return nil, storeFailure()
						}
						id = sf.ID
					}
				}
			}
		}
		if id == "" {
			for _, sf := range saved.Fields {
				if sf.Label == f.Name || sf.ID == f.Name {
					if id != "" {
						return nil, storeFailure()
					}
					id = sf.ID
				}
			}
		}
		if id == "" || !refSafe(id) {
			return nil, storeFailure()
		}
		if f.Type == "OTP" {
			verified := false
			for _, sf := range saved.Fields {
				if sf.ID == id && hasNativeOTPPrefix(sf.ID) && sf.Type == "OTP" && strings.TrimSpace(sf.TOTP) != "" {
					verified = true
					break
				}
			}
			if !verified {
				return nil, storeOTPFailure()
			}
		}
		refs[f.Name] = "op://" + saved.Vault.ID + "/" + saved.ID + "/" + id
	}
	return wire.SecretStoreResult{Target: t, References: refs}, nil
}
