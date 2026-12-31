package main

// Offline legacy capture conversion (#38974, #13502).
//
// The frozen built-in capture tables (assistant_captures plus the kind="capture" rows of
// assistant_info_categories) are handed to the signed package as one bounded page. This converter is pure: it
// opens no database, requests no credential, creates no runtime permission and makes no hub call. It turns the
// page into the same five record collections the online writer maintains, using the shared captureIndexEntries
// plan and the same canonical JSON encoding, so imported rows and rows written by the plugin have identical keys,
// sort keys and values. The Manager owns the target transaction, CAS, quota and the existing-record reuse decision;
// this package only rejects an ambiguous or unrepresentable page as a whole.
//
// The private namespace is deliberately absent from persona-extension.json and every contribution. It is reachable
// only in the dedicated process started with --captures-legacy-migration and a one-time migration_context token.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	legacyMigrationArg     = "--captures-legacy-migration"
	legacyMigrationNS      = "captures_migration"
	legacyMigrationMethod  = "convert"
	legacyMigrationDomain  = "captures"
	legacyFormatVersion    = 1
	legacyPageMost         = 200
	legacySpaceMost        = 128
	legacyCategoryRowsMost = legacyPageMost * categoryLimit
	legacyTitleMost        = 200
	legacyTrackMost        = 128
	legacyActionMost       = 32
	legacyRefMost          = 1024
	legacyFieldMost        = 64
	legacyCategoryNameMost = 64
)

// Stable failure codes. Error text carries only a trusted field location (array index and field name), never the
// untrusted source value, so a hostile URL, timestamp or unknown field name cannot be echoed into logs or replies.
type legacyErrorKind string

const (
	legacyInvalidJSON  legacyErrorKind = "invalid_json"
	legacyInvalidValue legacyErrorKind = "invalid_value"
	legacyMissingField legacyErrorKind = "missing_field"
	legacyConflict     legacyErrorKind = "conflict"
	legacyDanglingRef  legacyErrorKind = "dangling_ref"
	legacyTooLarge     legacyErrorKind = "too_large"
	legacyDuplicateKey legacyErrorKind = "duplicate_key"
	legacyCaseAlias    legacyErrorKind = "case_alias"
)

type legacyFieldError struct {
	Field string
	Kind  legacyErrorKind
}

func (e *legacyFieldError) Error() string {
	return "captures legacy conversion: " + string(e.Kind) + " at " + e.Field
}

func legacyFieldErrorf(field string, kind legacyErrorKind) error {
	return &legacyFieldError{Field: field, Kind: kind}
}

// legacySort is the sort JSON written by the built-in module. Model and At stay in the frozen table for traceability
// and are deliberately not copied into the plugin record.
type legacySort struct {
	Track      string     `json:"track"`
	Action     string     `json:"action"`
	Title      string     `json:"title"`
	Deep       bool       `json:"deep"`
	Confidence float64    `json:"confidence"`
	AutoFile   *bool      `json:"auto_file"`
	Model      string     `json:"model"`
	At         *time.Time `json:"at"`
}

// legacyFiledTo is the built-in filed_to JSON. kind is accepted but not stored: the plugin FiledTo carries track and
// ref only, and the ref prefix (inbox/ space file versus docs/ knowledge-base document) is preserved verbatim.
type legacyFiledTo struct {
	Kind  string `json:"kind"`
	Track string `json:"track"`
	Ref   string `json:"ref"`
}

type legacyCaptureRow struct {
	ID        string          `json:"id"`
	ClientID  string          `json:"client_id"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Source    string          `json:"source"`
	Kind      string          `json:"kind"`
	Text      string          `json:"text"`
	URL       string          `json:"url"`
	SpaceHint string          `json:"space_hint"`
	Status    string          `json:"status"`
	Sort      json.RawMessage `json:"sort"`
	FiledTo   json.RawMessage `json:"filed_to"`
	Attempts  int             `json:"attempts"`
	Error     string          `json:"error"`
}

type legacyCategoryRow struct {
	Ref           string    `json:"ref"`
	Category      *string   `json:"category"`
	By            string    `json:"by"`
	Model         string    `json:"model"`
	RemovedByUser bool      `json:"removed_by_user"`
	TaggedAt      time.Time `json:"tagged_at"`
}

// legacySpaceDefaults carries the Manager-trusted default categories of a space (track). It is configuration the
// Manager verified, not payload from the capture, and it is only merged into still-new rows.
type legacySpaceDefaults struct {
	Slug              string   `json:"slug"`
	DefaultCategories []string `json:"default_categories"`
}

type legacyPage struct {
	Captures   []legacyCaptureRow    `json:"captures"`
	Categories []legacyCategoryRow   `json:"categories"`
	Spaces     []legacySpaceDefaults `json:"spaces,omitempty"`
}

type legacyConvertRequest struct {
	Version int             `json:"version"`
	Domain  string          `json:"domain"`
	Token   string          `json:"token"`
	Rows    json.RawMessage `json:"rows"`
}

// LegacyWireOp is one destination put for the Manager to replay through the frozen import transaction.
type LegacyWireOp struct {
	Collection string `json:"collection"`
	Key        string `json:"key"`
	SortKeyB64 string `json:"sort_key_b64"`
	DataB64    string `json:"data_b64"`
}

type legacySummary struct {
	Domain       string           `json:"domain"`
	Version      int              `json:"version"`
	Total        int              `json:"total"`
	StatusCounts map[string]int   `json:"status_counts"`
	Counts       map[string]int64 `json:"counts"`
	Digest       string           `json:"digest"`
}

type legacyResult struct {
	Version int            `json:"version"`
	Summary legacySummary  `json:"summary"`
	Ops     []LegacyWireOp `json:"ops"`
}

// ConvertLegacyPage is the pure converter used by the private RPC handler and tests.
func ConvertLegacyPage(raw json.RawMessage) (legacyResult, error) {
	var page legacyPage
	if err := strictLegacyJSON("page", raw, &page); err != nil {
		return legacyResult{}, err
	}
	if len(page.Captures) > legacyPageMost {
		return legacyResult{}, legacyFieldErrorf("captures", legacyTooLarge)
	}
	if len(page.Categories) > legacyCategoryRowsMost {
		return legacyResult{}, legacyFieldErrorf("categories", legacyTooLarge)
	}
	if len(page.Spaces) > legacySpaceMost {
		return legacyResult{}, legacyFieldErrorf("spaces", legacyTooLarge)
	}

	defaults := make(map[string][]string, len(page.Spaces))
	for i, space := range page.Spaces {
		path := fmt.Sprintf("spaces[%d]", i)
		slug := strings.TrimSpace(space.Slug)
		if !validLegacyKey(slug, legacyTrackMost) {
			return legacyResult{}, legacyFieldErrorf(path+".slug", legacyInvalidValue)
		}
		if _, exists := defaults[slug]; exists {
			return legacyResult{}, legacyFieldErrorf(path+".slug", legacyConflict)
		}
		cats, err := validateLegacyCategories(path+".default_categories", space.DefaultCategories)
		if err != nil {
			return legacyResult{}, err
		}
		defaults[slug] = cats
	}

	rowsByID := make(map[string]legacyCaptureRow, len(page.Captures))
	ids := make([]string, 0, len(page.Captures))
	clientToID := make(map[string]string, len(page.Captures))
	for i := range page.Captures {
		row := page.Captures[i]
		path := fmt.Sprintf("captures[%d]", i)
		if err := validateLegacyCaptureRow(path, row); err != nil {
			return legacyResult{}, err
		}
		if prior, exists := rowsByID[row.ID]; exists {
			if !sameLegacyRow(prior, row) {
				return legacyResult{}, legacyFieldErrorf(path+".id", legacyConflict)
			}
			continue
		}
		rowsByID[row.ID] = row
		ids = append(ids, row.ID)
		if priorID, exists := clientToID[row.ClientID]; exists && priorID != row.ID {
			return legacyResult{}, legacyFieldErrorf(path+".client_id", legacyConflict)
		}
		clientToID[row.ClientID] = row.ID
	}

	categoriesByID := make(map[string][]legacyCategoryRow, len(ids))
	seenCategories := make(map[string]map[string]struct{}, len(ids))
	for i, category := range page.Categories {
		path := fmt.Sprintf("categories[%d]", i)
		if !validLegacyKey(category.Ref, ext.RecordKeyBytes) {
			return legacyResult{}, legacyFieldErrorf(path+".ref", legacyInvalidValue)
		}
		if _, known := rowsByID[category.Ref]; !known {
			return legacyResult{}, legacyFieldErrorf(path+".ref", legacyDanglingRef)
		}
		// Only the literal empty string is the no-category marker.
		if category.Category == nil {
			return legacyResult{}, legacyFieldErrorf(path+".category", legacyMissingField)
		}
		if *category.Category != "" {
			normalized := strings.ToLower(strings.TrimSpace(*category.Category))
			if !containsSortCategory(normalized) {
				return legacyResult{}, legacyFieldErrorf(path+".category", legacyInvalidValue)
			}
			if len([]rune(normalized)) > legacyCategoryNameMost {
				return legacyResult{}, legacyFieldErrorf(path+".category", legacyTooLarge)
			}
			if seenCategories[category.Ref] == nil {
				seenCategories[category.Ref] = map[string]struct{}{}
			}
			if _, duplicate := seenCategories[category.Ref][normalized]; duplicate {
				return legacyResult{}, legacyFieldErrorf(path+".category", legacyConflict)
			}
			seenCategories[category.Ref][normalized] = struct{}{}
		}
		categoriesByID[category.Ref] = append(categoriesByID[category.Ref], category)
	}

	captures := make([]Capture, 0, len(ids))
	for i, id := range ids {
		row := rowsByID[id]
		capture, err := buildLegacyCapture(fmt.Sprintf("captures[%d]", i), row, categoriesByID[id], defaults)
		if err != nil {
			return legacyResult{}, err
		}
		captures = append(captures, capture)
	}

	type plannedOp struct {
		entry captureIndexEntry
		data  []byte
	}
	ops := make([]plannedOp, 0, len(captures)*5)
	counts := make(map[string]int64)
	statusCounts := make(map[string]int)
	for i, capture := range captures {
		encoded, err := marshalRecordJSON(capture)
		if err != nil {
			return legacyResult{}, legacyFieldErrorf(fmt.Sprintf("captures[%d]", i), legacyInvalidValue)
		}
		if len(encoded) > maxInitialRecordBytes {
			return legacyResult{}, legacyFieldErrorf(fmt.Sprintf("captures[%d]", i), legacyTooLarge)
		}
		link, err := marshalRecordJSON(operationLink{CaptureID: capture.ID})
		if err != nil {
			return legacyResult{}, legacyFieldErrorf(fmt.Sprintf("captures[%d]", i), legacyInvalidValue)
		}
		statusCounts[string(capture.Status)]++
		for _, entry := range captureIndexEntries(capture) {
			data := encoded
			if entry.Link {
				data = link
			}
			ops = append(ops, plannedOp{entry: entry, data: data})
			counts[entry.Collection]++
		}
	}
	if len(ops) > ext.RecordBatchOperations {
		return legacyResult{}, legacyFieldErrorf("page", legacyTooLarge)
	}

	// Canonical commit order: collection then key. The SDK rejects duplicate (collection, key), and every capture
	// contributes at most one row per collection, but sort explicitly makes the digest input stable.
	sort.SliceStable(ops, func(i, j int) bool {
		if ops[i].entry.Collection != ops[j].entry.Collection {
			return ops[i].entry.Collection < ops[j].entry.Collection
		}
		return ops[i].entry.Key < ops[j].entry.Key
	})
	wireOps := make([]LegacyWireOp, 0, len(ops))
	digest := newLegacyDigest()
	for _, op := range ops {
		wireOps = append(wireOps, LegacyWireOp{
			Collection: op.entry.Collection,
			Key:        op.entry.Key,
			SortKeyB64: base64.StdEncoding.EncodeToString(op.entry.SortKey),
			DataB64:    base64.StdEncoding.EncodeToString(op.data),
		})
		digest.WriteString(op.entry.Collection)
		digest.Write([]byte{0})
		digest.WriteString(op.entry.Key)
		digest.Write([]byte{0})
		digest.Write(op.entry.SortKey)
		digest.Write([]byte{0})
		digest.Write(op.data)
		digest.Write([]byte{0})
	}

	return legacyResult{
		Version: legacyFormatVersion,
		Summary: legacySummary{
			Domain:       legacyMigrationDomain,
			Version:      legacyFormatVersion,
			Total:        len(captures),
			StatusCounts: statusCounts,
			Counts:       counts,
			Digest:       digest.Sum(),
		},
		Ops: wireOps,
	}, nil
}

func buildLegacyCapture(path string, row legacyCaptureRow, categoryRows []legacyCategoryRow, defaults map[string][]string) (Capture, error) {
	status := Status(row.Status)
	capture := Capture{
		ID:                CaptureID(row.ID),
		ClientOperationID: OperationID(row.ClientID),
		CreatedAt:         row.CreatedAt.UTC(),
		UpdatedAt:         row.UpdatedAt.UTC(),
		Source:            Source(row.Source),
		Kind:              Kind(row.Kind),
		Text:              row.Text,
		URL:               row.URL,
		SpaceHint:         row.SpaceHint,
		Status:            status,
		Attempts:          row.Attempts,
	}

	classification, err := decodeLegacyClassification(path+".sort", row.Sort, status)
	if err != nil {
		return Capture{}, err
	}
	capture.Classification = classification

	tagged, categories, err := buildLegacyCategories(path, row, categoryRows, defaults)
	if err != nil {
		return Capture{}, err
	}
	capture.Classification.Categories = categories
	capture.Classification.Tagged = tagged

	if status == StatusFiled {
		filedTo, err := decodeLegacyFiledTo(path+".filed_to", row.FiledTo)
		if err != nil {
			return Capture{}, err
		}
		capture.FiledTo = filedTo
	} else if hasNonEmptyFiledTo(row.FiledTo) {
		// The old column is jsonb NOT NULL DEFAULT '{}'; an empty object is the normal absent target for a
		// non-filed row. Only an actual target contradicts the status.
		return Capture{}, legacyFieldErrorf(path+".filed_to", legacyInvalidValue)
	}

	// Only an automatic sorted row continues filing. Built-in sorted rows without an explicit auto_file are manual
	// and must not be archived by the new permissive market default.
	if status == StatusSorted && classification.AutoFile != nil && *classification.AutoFile {
		capture.FileAttempts = min(row.Attempts, maxFileAttempts)
	}

	// Imported rows never carry a pending notice: no classification is happening in this transaction and no
	// notification may be manufactured from history.
	capture.Notice = nil
	return capture, nil
}

func decodeLegacyClassification(field string, raw json.RawMessage, status Status) (Classification, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "{}" {
		if status == StatusSorted {
			// A sorted row without a sort object is corrupt, but the explicit false below still protects it from
			// auto-filing; the status itself is preserved.
			return Classification{AutoFile: boolPointer(false)}, nil
		}
		return Classification{}, nil
	}
	var sort legacySort
	if err := strictLegacyJSON(field, trimmed, &sort); err != nil {
		return Classification{}, err
	}
	classification := Classification{
		Title:      oneLine(sort.Title),
		Track:      strings.TrimSpace(sort.Track),
		Action:     sort.Action,
		Confidence: sort.Confidence,
		Deep:       sort.Deep,
	}
	if len([]rune(classification.Title)) > legacyTitleMost {
		return Classification{}, legacyFieldErrorf(field+".title", legacyTooLarge)
	}
	// An unmatched space leaves track empty; only a present value is validated.
	if classification.Track != "" && !validLegacyKey(classification.Track, legacyTrackMost) {
		return Classification{}, legacyFieldErrorf(field+".track", legacyInvalidValue)
	}
	if len(classification.Action) > legacyActionMost || strings.ContainsFunc(classification.Action, unicode.IsControl) {
		return Classification{}, legacyFieldErrorf(field+".action", legacyInvalidValue)
	}
	if sort.Confidence < 0 || sort.Confidence > 1 {
		return Classification{}, legacyFieldErrorf(field+".confidence", legacyInvalidValue)
	}
	switch status {
	case StatusSorted:
		// The built-in writer omits auto_file when false. Missing means the owner's manual item: explicit false.
		classification.AutoFile = sort.AutoFile
		if classification.AutoFile == nil {
			classification.AutoFile = boolPointer(false)
		}
	case StatusFiled:
		classification.AutoFile = sort.AutoFile
	default:
		// Only the sorted/filed states file; keep the value if the frozen row carries one but never infer it.
		classification.AutoFile = sort.AutoFile
	}
	return classification, nil
}

func decodeLegacyFiledTo(field string, raw json.RawMessage) (*FiledTo, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || isEmptyJSONObject(trimmed) {
		return nil, legacyFieldErrorf(field, legacyMissingField)
	}
	var filed legacyFiledTo
	if err := strictLegacyJSON(field, trimmed, &filed); err != nil {
		return nil, err
	}
	ref := strings.TrimSpace(filed.Ref)
	if !validLegacyKey(ref, legacyRefMost) {
		return nil, legacyFieldErrorf(field+".ref", legacyInvalidValue)
	}
	track := strings.TrimSpace(filed.Track)
	if track != "" && !validLegacyKey(track, legacyTrackMost) {
		return nil, legacyFieldErrorf(field+".track", legacyInvalidValue)
	}
	return &FiledTo{Track: track, Ref: ref}, nil
}

// hasNonEmptyFiledTo reports whether a non-filed row carries an actual filed_to object. The old table default is
// the empty JSON object {}, which is semantically absent and must be accepted.
func hasNonEmptyFiledTo(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || isEmptyJSONObject(trimmed) {
		return false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		// A malformed value is rejected by the strict decoder on the filed path; here it is non-empty evidence.
		return true
	}
	return len(object) > 0
}

func isEmptyJSONObject(raw []byte) bool {
	if string(bytes.TrimSpace(raw)) == "{}" {
		return true
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return false
	}
	return len(object) == 0
}

func buildLegacyCategories(path string, row legacyCaptureRow, rows []legacyCategoryRow, defaults map[string][]string) (bool, []Category, error) {
	incoming := make([]Category, 0, len(rows))
	for _, category := range rows {
		// Content and presence were validated with the global categories[i] path before grouping.
		name := strings.ToLower(strings.TrimSpace(*category.Category))
		incoming = append(incoming, Category{Name: name, RemovedByUser: category.RemovedByUser})
	}

	// Protect pending notes in the active list even before their first classification.
	tagged := len(rows) > 0
	if Status(row.Status) == StatusNew && row.SpaceHint != "" {
		trusted, known := defaults[row.SpaceHint]
		tagged = tagged && known
		for _, name := range trusted {
			incoming = append(incoming, Category{Name: name})
		}
	}
	merged, hasLive := mergeCategories(nil, incoming)
	if len(merged) > categoryLimit*2 {
		return false, nil, legacyFieldErrorf(path+".categories", legacyTooLarge)
	}
	return tagged || hasLive, merged, nil
}

func validateLegacyCategories(field string, names []string) ([]string, error) {
	if len(names) > categoryLimit {
		return nil, legacyFieldErrorf(field, legacyTooLarge)
	}
	out := make([]string, 0, len(names))
	seen := map[string]struct{}{}
	for _, name := range names {
		normalized := strings.ToLower(strings.TrimSpace(name))
		if normalized == "" || !containsSortCategory(normalized) {
			return nil, legacyFieldErrorf(field, legacyInvalidValue)
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out, nil
}

func containsSortCategory(name string) bool {
	for _, candidate := range sortCategories {
		if candidate == name {
			return true
		}
	}
	return false
}

func validateLegacyCaptureRow(path string, row legacyCaptureRow) error {
	if !validLegacyKey(row.ID, ext.RecordKeyBytes) {
		return legacyFieldErrorf(path+".id", legacyInvalidValue)
	}
	if !validLegacyKey(row.ClientID, ext.RecordKeyBytes) {
		return legacyFieldErrorf(path+".client_id", legacyInvalidValue)
	}
	if row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		return legacyFieldErrorf(path+".created_at", legacyMissingField)
	}
	if row.Attempts < 0 {
		return legacyFieldErrorf(path+".attempts", legacyInvalidValue)
	}
	if !validLegacyText(row.Source, legacyFieldMost) || !validLegacyText(row.Kind, legacyFieldMost) {
		return legacyFieldErrorf(path+".source", legacyInvalidValue)
	}
	switch Status(row.Status) {
	case StatusNew, StatusFailed, StatusSorted, StatusFiled, StatusDismissed:
	default:
		return legacyFieldErrorf(path+".status", legacyInvalidValue)
	}
	if !utf8.ValidString(row.Text) || len(row.Text) > textMost {
		return legacyFieldErrorf(path+".text", legacyTooLarge)
	}
	if !utf8.ValidString(row.URL) || len(row.URL) > urlMost {
		return legacyFieldErrorf(path+".url", legacyTooLarge)
	}
	if row.Text == "" && row.URL == "" {
		return legacyFieldErrorf(path+".text", legacyMissingField)
	}
	if row.URL != "" {
		if strings.ContainsFunc(row.URL, unicode.IsSpace) || strings.ContainsFunc(row.URL, unicode.IsControl) {
			return legacyFieldErrorf(path+".url", legacyInvalidValue)
		}
		u, err := url.Parse(row.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return legacyFieldErrorf(path+".url", legacyInvalidValue)
		}
	}
	if !utf8.ValidString(row.SpaceHint) || len(row.SpaceHint) > 128 || strings.ContainsFunc(row.SpaceHint, unicode.IsControl) {
		return legacyFieldErrorf(path+".space_hint", legacyInvalidValue)
	}
	if !utf8.ValidString(row.Error) || len(row.Error) > 4096 {
		return legacyFieldErrorf(path+".error", legacyTooLarge)
	}
	return nil
}

func validLegacyKey(value string, max int) bool {
	return value != "" && len(value) <= max && utf8.ValidString(value) && !strings.ContainsRune(value, 0) &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func validLegacyText(value string, max int) bool {
	return value != "" && len(value) <= max && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func sameLegacyRow(a, b legacyCaptureRow) bool {
	return a.ClientID == b.ClientID && a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt) &&
		a.Source == b.Source && a.Kind == b.Kind && a.Text == b.Text && a.URL == b.URL &&
		a.SpaceHint == b.SpaceHint && a.Status == b.Status && a.Attempts == b.Attempts &&
		bytes.Equal(bytes.TrimSpace(a.Sort), bytes.TrimSpace(b.Sort)) &&
		semanticFiledToEqual(a.FiledTo, b.FiledTo)
}

func semanticFiledToEqual(a, b json.RawMessage) bool {
	if hasNonEmptyFiledTo(a) != hasNonEmptyFiledTo(b) {
		return false
	}
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

// legacyKnownJSONKeys is the exact canonical field vocabulary of every migration object. Case-fold aliases such
// as AUTO_FILE must be rejected instead of being matched case-insensitively by encoding/json.
var legacyKnownJSONKeys = func() map[string]struct{} {
	types := []reflect.Type{
		reflect.TypeOf(legacyPage{}), reflect.TypeOf(legacyCaptureRow{}), reflect.TypeOf(legacyCategoryRow{}),
		reflect.TypeOf(legacySpaceDefaults{}), reflect.TypeOf(legacySort{}), reflect.TypeOf(legacyFiledTo{}),
		reflect.TypeOf(legacyConvertRequest{}),
	}
	known := map[string]struct{}{}
	for _, typ := range types {
		for i := range typ.NumField() {
			name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				known[name] = struct{}{}
			}
		}
	}
	return known
}()

// strictLegacyJSON decodes one JSON value, rejecting invalid UTF-8, duplicate or case-aliased keys, unknown fields
// and trailing tokens. All failures use a stable error code and the trusted field location; decoder text that could
// echo an untrusted value is never returned.
func strictLegacyJSON(field string, raw []byte, dst any) error {
	if !utf8.Valid(raw) {
		return legacyFieldErrorf(field, legacyInvalidJSON)
	}
	if err := validateLegacyJSONKeys(field, raw); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return legacyFieldErrorf(field, legacyInvalidJSON)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return legacyFieldErrorf(field, legacyInvalidJSON)
	}
	return nil
}

// jsonKeyFrame tracks one object/array frame while walking the token stream. Object frames flip expectingKey so
// the scanner can tell an object key string from a string value.
type jsonKeyFrame struct {
	object    bool
	expectKey bool
	seenKeys  map[string]struct{}
}

func validateLegacyJSONKeys(field string, raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var stack []jsonKeyFrame
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return legacyFieldErrorf(field, legacyInvalidJSON)
		}
		switch value := token.(type) {
		case json.Delim:
			switch value {
			case '{':
				stack = append(stack, jsonKeyFrame{object: true, expectKey: true, seenKeys: map[string]struct{}{}})
			case '[':
				stack = append(stack, jsonKeyFrame{})
			case '}', ']':
				if len(stack) == 0 {
					return legacyFieldErrorf(field, legacyInvalidJSON)
				}
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].object {
					// The just-closed container was a value of the parent object.
					stack[len(stack)-1].expectKey = true
				}
			}
		case string:
			if len(stack) > 0 && stack[len(stack)-1].object && stack[len(stack)-1].expectKey {
				key := value
				folded := canonicalCaseFold(key)
				if _, duplicate := stack[len(stack)-1].seenKeys[folded]; duplicate {
					return legacyFieldErrorf(field, legacyDuplicateKey)
				}
				stack[len(stack)-1].seenKeys[folded] = struct{}{}
				if canonical, known := legacyCanonicalKey(folded); known && canonical != key {
					return legacyFieldErrorf(field+"."+canonical, legacyCaseAlias)
				}
				stack[len(stack)-1].expectKey = false
			} else if len(stack) > 0 && stack[len(stack)-1].object {
				stack[len(stack)-1].expectKey = true
			}
		default:
			if len(stack) > 0 && stack[len(stack)-1].object && !stack[len(stack)-1].expectKey {
				stack[len(stack)-1].expectKey = true
			}
		}
	}
}

func legacyCanonicalKey(folded string) (string, bool) {
	for key := range legacyKnownJSONKeys {
		if canonicalCaseFold(key) == folded {
			return key, true
		}
	}
	return "", false
}

// legacyDigest hashes the canonical ops and their source field values. It mirrors the Health converter digest
// framing so the Manager can verify one imported page deterministically.
type legacyDigest struct {
	h interface {
		Write([]byte) (int, error)
		Sum(b []byte) []byte
	}
}

func newLegacyDigest() *legacyDigest { return &legacyDigest{h: sha256.New()} }

func (d *legacyDigest) WriteString(s string) { _, _ = d.h.Write([]byte(s)) }
func (d *legacyDigest) Write(p []byte)       { _, _ = d.h.Write(p) }
func (d *legacyDigest) Sum() string {
	return hex.EncodeToString(d.h.Sum(nil))
}

func boolPointer(value bool) *bool { return &value }

// legacyMigrationContext is the Manager's one-time init proof. It is not a hub credential.
type legacyMigrationContext struct {
	Token        string `json:"token"`
	Installation string `json:"installation,omitempty"`
}

type migrationService struct {
	context legacyMigrationContext
}

func legacyMigrationProcess(args []string) bool {
	return len(args) == 1 && args[0] == legacyMigrationArg
}

// legacyMigrationContextPresent reports whether the initialize params carry the key at all, regardless of its
// value type or validity. The ordinary process rejects it on presence; the migration process validates it.
func legacyMigrationContextPresent(init *ext.Init) bool {
	if init == nil || len(init.Raw) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(init.Raw, &fields); err != nil {
		// Malformed initialize JSON is rejected by the protocol layer; a present key that cannot be parsed as an
		// object is still a migration-mode signal and must not start the ordinary runtime.
		return bytes.Contains(init.Raw, []byte(`"migration_context"`))
	}
	_, present := fields["migration_context"]
	return present
}

func legacyMigrationContextFromInit(init *ext.Init) (legacyMigrationContext, bool) {
	if init == nil || len(init.Raw) == 0 {
		return legacyMigrationContext{}, false
	}
	var config struct {
		Migration *legacyMigrationContext `json:"migration_context"`
	}
	// The initialize envelope carries many protocol fields this narrow config ignores; decode it leniently and
	// validate only the migration context shape. Presence is enforced separately by the ordinary runtime.
	if err := json.Unmarshal(init.Raw, &config); err != nil || config.Migration == nil ||
		config.Migration.Token == "" {
		return legacyMigrationContext{}, false
	}
	return *config.Migration, true
}

func (m *migrationService) handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method != legacyMigrationMethod {
		return nil, ext.UnknownMethod(method)
	}
	var request legacyConvertRequest
	if err := strictLegacyJSON("request", params, &request); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	if request.Token == "" || request.Token != m.context.Token {
		return nil, &ext.Error{Code: "permission_denied", Message: "migration context required"}
	}
	if request.Version != legacyFormatVersion {
		return nil, &ext.Error{Code: "invalid_params", Message: "unsupported migration format"}
	}
	if request.Domain != legacyMigrationDomain {
		return nil, &ext.Error{Code: "invalid_params", Message: "unknown migration domain"}
	}
	result, err := ConvertLegacyPage(request.Rows)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_source", Message: err.Error()}
	}
	return result, nil
}
