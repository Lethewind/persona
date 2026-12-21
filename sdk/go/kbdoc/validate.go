package kbdoc

import (
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
)

// ValidateAssetID checks a logical asset id: it is required, at most
// MaxAssetIDLen bytes, and uses only unreserved URL-safe characters. An id is
// a single logical segment, so "." and ".." and any separator are rejected;
// the id can never encode a path traversal or host path.
func ValidateAssetID(id AssetID) error {
	return validateToken("id", string(id), MaxAssetIDLen)
}

// ValidateDomainID checks a logical domain record id with the same single
// segment rule as an asset id.
func ValidateDomainID(id DomainID) error {
	return validateToken("domain_id", string(id), MaxAssetIDLen)
}

// ValidateAssetPut checks one bounded asset write.
func ValidateAssetPut(a AssetPut) error {
	if err := ValidateAssetID(a.ID); err != nil {
		return err
	}
	if !validAssetKind(a.Kind) {
		return invalidField("kind", "must be one of image, file or audio")
	}
	if a.MIME == "" {
		return invalidField("mime", "is required")
	}
	if len(a.MIME) > MaxMIMELen || !strings.Contains(a.MIME, "/") || strings.ContainsAny(a.MIME, " \t\r\n") {
		return invalidField("mime", "is not a valid MIME type")
	}
	if len(a.Data) == 0 {
		return invalidField("data", "must not be empty")
	}
	if len(a.Data) > MaxAssetBytes {
		return invalidField("data", "exceeds the "+strconv.Itoa(MaxAssetBytes)+"-byte asset limit")
	}
	if a.SHA256 != "" {
		if len(a.SHA256) != 64 {
			return invalidField("sha256", "must be 64 hexadecimal characters")
		}
		if _, err := hex.DecodeString(a.SHA256); err != nil {
			return invalidField("sha256", "must be 64 hexadecimal characters")
		}
	}
	return nil
}

// ValidateDocPart checks one document part write.
func ValidateDocPart(p DocPart) error {
	if !validDocKind(p.Kind) {
		return invalidField("kind", "must be one of the known document kinds")
	}
	if p.Name != "" {
		if err := validateToken("name", p.Name, MaxAssetIDLen); err != nil {
			return err
		}
	}
	if len(p.Content) == 0 {
		return invalidField("content", "must not be empty")
	}
	if p.Revision < 0 {
		return invalidField("revision", "must not be negative")
	}
	return nil
}

// ValidateBookPatch checks one CAS whole-book replacement. The book's JSON
// schema and content limits are owned and enforced by the Core.
func ValidateBookPatch(p BookPatch) error {
	if !validBookName(p.Book) {
		return invalidField("book", "must be one of photos, artifacts or meeting")
	}
	if p.Revision < 0 {
		return invalidField("revision", "must not be negative")
	}
	if len(p.Data) == 0 {
		return invalidField("data", "must not be empty")
	}
	return nil
}

// ValidateCommit checks the shape and bounds of one atomic commit.
func ValidateCommit(c Commit) error {
	if err := ValidateDomainID(c.DomainID); err != nil {
		return err
	}
	if len(c.IdempotencyKey) > MaxIdempotencyKeyLen {
		return invalidField("idempotency_key", "is too long")
	}
	if c.BaseRevision < 0 {
		return invalidField("base_revision", "must not be negative")
	}
	if len(c.Docs) > MaxDocParts {
		return invalidField("docs", "has more than "+strconv.Itoa(MaxDocParts)+" parts")
	}
	for i, p := range c.Docs {
		if err := ValidateDocPart(p); err != nil {
			return prefixField("docs["+strconv.Itoa(i)+"]", err)
		}
	}
	if len(c.DeleteDocs) > MaxDocParts {
		return invalidField("delete_docs", "has more than "+strconv.Itoa(MaxDocParts)+" parts")
	}
	for i, k := range c.DeleteDocs {
		if !validDocKind(k) {
			return prefixField("delete_docs["+strconv.Itoa(i)+"]", invalidField("kind", "must be one of the known document kinds"))
		}
	}
	for i, a := range c.Assets {
		if err := ValidateAssetPut(a); err != nil {
			return prefixField("assets["+strconv.Itoa(i)+"]", err)
		}
	}
	for i, b := range c.ReplaceBooks {
		if err := ValidateBookPatch(b); err != nil {
			return prefixField("replace_books["+strconv.Itoa(i)+"]", err)
		}
	}
	return nil
}

// ValidateListQuery checks a page request: a negative limit is rejected; an
// over-large limit is cut by Clamped.
func ValidateListQuery(q ListQuery) error {
	if q.Limit < 0 {
		return invalidField("limit", "must not be negative")
	}
	return nil
}

// Clamped returns q with its limit cut to MaxListLimit. A zero limit is left
// for the Core to replace with DefaultListLimit.
func (q ListQuery) Clamped() ListQuery {
	if q.Limit > MaxListLimit {
		q.Limit = MaxListLimit
	}
	return q
}

func validDocKind(k DocKind) bool {
	switch k {
	case DocMeta, DocSegments, DocTranscript, DocSummary, DocMinutes, DocRecap, DocMeeting:
		return true
	}
	return false
}

func validAssetKind(k AssetKind) bool {
	switch k {
	case AssetImage, AssetFile, AssetAudio:
		return true
	}
	return false
}

func validBookName(b BookName) bool {
	switch b {
	case BookPhotos, BookArtifacts, BookMeeting:
		return true
	}
	return false
}

// validateToken enforces the single-segment logical-id rule. Allowed runes are
// ASCII letters, digits, '.', '_' and '-'; the exact segments "." and ".." are
// refused even though their runes are allowed.
func validateToken(field, value string, max int) error {
	if value == "" {
		return invalidField(field, "is required")
	}
	if len(value) > max {
		return invalidField(field, "is longer than "+strconv.Itoa(max)+" characters")
	}
	if value == "." || value == ".." {
		return invalidField(field, "must not be a path segment")
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			continue
		}
		return invalidField(field, "contains an illegal character")
	}
	return nil
}

// prefixField names the containing slice element in a nested validation error.
// Validators build a fresh *Error per call, so annotating it in place is safe.
func prefixField(prefix string, err error) error {
	var e *Error
	if errors.As(err, &e) {
		if e.Field != "" {
			e.Field = prefix + "." + e.Field
		} else {
			e.Field = prefix
		}
	}
	return err
}
