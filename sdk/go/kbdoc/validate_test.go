package kbdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestValidateAssetIDAccept(t *testing.T) {
	long := AssetID(strings.Repeat("a", MaxAssetIDLen))
	for _, id := range []AssetID{
		"a",
		"photo-3",
		"7c9e6679-7425-40de-944b-e07fc1f90ae7",
		"abc123",
		"UPPER.CASE_1-2",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		long,
	} {
		if err := ValidateAssetID(id); err != nil {
			t.Errorf("ValidateAssetID(%q) rejected: %v", id, err)
		}
	}
}

func TestValidateAssetIDReject(t *testing.T) {
	tooLong := AssetID(strings.Repeat("a", MaxAssetIDLen+1))
	for _, id := range []AssetID{
		"",
		tooLong,
		".",
		"..",
		"../etc/passwd",
		"a/../b",
		"a/b",
		`a\b`,
		"photo:3",
		"a b",
		"a\tb",
		"a\nb",
		"a*b",
		"a?b",
		"a|b",
		"a\x00b",
	} {
		err := ValidateAssetID(id)
		if err == nil {
			t.Errorf("ValidateAssetID(%q) accepted, want rejection", id)
			continue
		}
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams {
			t.Errorf("ValidateAssetID(%q) error = %v, want *Error invalid_params", id, err)
		}
	}
}

func TestValidateDomainID(t *testing.T) {
	if err := ValidateDomainID("domain-1"); err != nil {
		t.Fatalf("valid domain id rejected: %v", err)
	}
	for _, id := range []DomainID{"", "../x", "a/b", "a b"} {
		err := ValidateDomainID(id)
		if err == nil {
			t.Errorf("ValidateDomainID(%q) accepted, want rejection", id)
			continue
		}
		var ke *Error
		if !errors.As(err, &ke) || ke.Field != "domain_id" || ke.Code != CodeInvalidParams {
			t.Errorf("ValidateDomainID(%q) error = %v, want domain_id invalid_params", id, err)
		}
	}
}

func validAssetPut() AssetPut {
	return AssetPut{ID: "photo-1", Kind: AssetImage, MIME: "image/jpeg", Data: []byte("bytes")}
}

func TestValidateAssetPutAccept(t *testing.T) {
	a := validAssetPut()
	a.Data = make([]byte, MaxAssetBytes) // exactly the ceiling
	if err := ValidateAssetPut(a); err != nil {
		t.Fatalf("exact-limit asset rejected: %v", err)
	}

	a = validAssetPut()
	a.SHA256 = strings.Repeat("a", 64)
	if err := ValidateAssetPut(a); err != nil {
		t.Fatalf("valid sha256 rejected: %v", err)
	}

	a = validAssetPut()
	a.Kind = AssetFile
	a.MIME = "application/pdf"
	if err := ValidateAssetPut(a); err != nil {
		t.Fatalf("file kind rejected: %v", err)
	}
}

func TestValidateAssetPutReject(t *testing.T) {
	cases := []struct {
		name string
		edit func(*AssetPut)
	}{
		{"bad id", func(a *AssetPut) { a.ID = "../x" }},
		{"unknown kind", func(a *AssetPut) { a.Kind = "video" }},
		{"empty mime", func(a *AssetPut) { a.MIME = "" }},
		{"mime without slash", func(a *AssetPut) { a.MIME = "jpeg" }},
		{"mime with space", func(a *AssetPut) { a.MIME = "image /jpeg" }},
		{"empty data", func(a *AssetPut) { a.Data = nil }},
		{"oversized data", func(a *AssetPut) { a.Data = make([]byte, MaxAssetBytes+1) }},
		{"sha wrong length", func(a *AssetPut) { a.SHA256 = "abc" }},
		{"sha non hex", func(a *AssetPut) { a.SHA256 = strings.Repeat("z", 64) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := validAssetPut()
			tc.edit(&a)
			err := ValidateAssetPut(a)
			if err == nil {
				t.Fatalf("asset put accepted for %s", tc.name)
			}
			var ke *Error
			if !errors.As(err, &ke) || ke.Code != CodeInvalidParams {
				t.Fatalf("error = %v, want invalid_params *Error", err)
			}
		})
	}
}

func TestValidateDocPart(t *testing.T) {
	for _, kind := range []DocKind{DocMeta, DocSegments, DocTranscript, DocSummary, DocMinutes, DocRecap, DocMeeting} {
		p := DocPart{Kind: kind, Content: []byte("x")}
		if err := ValidateDocPart(p); err != nil {
			t.Errorf("kind %q rejected: %v", kind, err)
		}
	}
	if err := ValidateDocPart(DocPart{Kind: "unknown", Content: []byte("x")}); err == nil {
		t.Error("unknown doc kind accepted")
	}
	if err := ValidateDocPart(DocPart{Kind: DocMeta}); err == nil {
		t.Error("empty content accepted")
	}
	if err := ValidateDocPart(DocPart{Kind: DocMeta, Content: []byte("x"), Revision: -1}); err == nil {
		t.Error("negative revision accepted")
	}
	if err := ValidateDocPart(DocPart{Kind: DocMeta, Content: []byte("x"), Name: "../evil"}); err == nil {
		t.Error("traversal name accepted")
	}
}

func TestValidateBookPatch(t *testing.T) {
	for _, book := range []BookName{BookPhotos, BookArtifacts, BookMeeting} {
		p := BookPatch{Book: book, Revision: 1, Data: []byte("{}")}
		if err := ValidateBookPatch(p); err != nil {
			t.Errorf("book %q rejected: %v", book, err)
		}
	}
	if err := ValidateBookPatch(BookPatch{Book: "other", Data: []byte("{}")}); err == nil {
		t.Error("unknown book accepted")
	}
	if err := ValidateBookPatch(BookPatch{Book: BookPhotos, Data: nil}); err == nil {
		t.Error("empty book data accepted")
	}
	if err := ValidateBookPatch(BookPatch{Book: BookPhotos, Revision: -1, Data: []byte("{}")}); err == nil {
		t.Error("negative book revision accepted")
	}
}

func validCommit() Commit {
	return Commit{
		DomainID: "7c9e6679-7425-40de-944b-e07fc1f90ae7",
		Docs:     []DocPart{{Kind: DocMinutes, Content: []byte("# m")}},
		Assets:   []AssetPut{validAssetPut()},
		ReplaceBooks: []BookPatch{
			{Book: BookPhotos, Revision: 1, Data: []byte(`{"photos":[]}`)},
		},
	}
}

func TestValidateCommitAccept(t *testing.T) {
	if err := ValidateCommit(validCommit()); err != nil {
		t.Fatalf("valid commit rejected: %v", err)
	}
	c := validCommit()
	c.Docs = make([]DocPart, MaxDocParts)
	for i := range c.Docs {
		c.Docs[i] = DocPart{Kind: DocMeta, Content: []byte("x")}
	}
	if err := ValidateCommit(c); err != nil {
		t.Fatalf("exact MaxDocParts rejected: %v", err)
	}
	// A commit with no changes is still structurally valid; unchanged outcomes
	// are reported in the receipt.
	if err := ValidateCommit(Commit{DomainID: "d"}); err != nil {
		t.Fatalf("empty-body commit rejected: %v", err)
	}
	// Deleting owned auxiliary parts is a valid strongly typed group member.
	if err := ValidateCommit(Commit{DomainID: "d", DeleteDocs: []DocKind{DocSummary, DocMinutes, DocRecap}}); err != nil {
		t.Fatalf("delete-docs commit rejected: %v", err)
	}
}

func TestValidateCommitReject(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Commit)
		want string
	}{
		{"missing domain", func(c *Commit) { c.DomainID = "" }, "domain_id"},
		{"traversal domain", func(c *Commit) { c.DomainID = "../x" }, "domain_id"},
		{"too many docs", func(c *Commit) {
			c.Docs = make([]DocPart, MaxDocParts+1)
			for i := range c.Docs {
				c.Docs[i] = DocPart{Kind: DocMeta, Content: []byte("x")}
			}
		}, "docs"},
		{"too many delete docs", func(c *Commit) {
			c.DeleteDocs = make([]DocKind, MaxDocParts+1)
			for i := range c.DeleteDocs {
				c.DeleteDocs[i] = DocSummary
			}
		}, "delete_docs"},
		{"unknown delete doc kind", func(c *Commit) {
			c.DeleteDocs = []DocKind{DocKind("nope")}
		}, "delete_docs[0]"},
		{"nested bad doc", func(c *Commit) {
			c.Docs = []DocPart{{Kind: DocMeta, Content: nil}}
		}, "docs[0].content"},
		{"nested bad asset", func(c *Commit) {
			c.Assets = []AssetPut{{ID: "ok", Kind: AssetImage, MIME: "image/jpeg"}}
		}, "assets[0].data"},
		{"nested bad book", func(c *Commit) {
			c.ReplaceBooks = []BookPatch{{Book: BookPhotos}}
		}, "replace_books[0].data"},
		{"negative base revision", func(c *Commit) { c.BaseRevision = -2 }, "base_revision"},
		{"long idempotency key", func(c *Commit) { c.IdempotencyKey = strings.Repeat("k", MaxIdempotencyKeyLen+1) }, "idempotency_key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validCommit()
			tc.edit(&c)
			err := ValidateCommit(c)
			if err == nil {
				t.Fatalf("commit accepted for %s", tc.name)
			}
			var ke *Error
			if !errors.As(err, &ke) {
				t.Fatalf("error %v is not *Error", err)
			}
			if !strings.Contains(ke.Field, tc.want) {
				t.Fatalf("field = %q, want it to contain %q (err: %v)", ke.Field, tc.want, err)
			}
		})
	}
}

func TestListQuery(t *testing.T) {
	if err := ValidateListQuery(ListQuery{Limit: -1}); err == nil {
		t.Error("negative limit accepted")
	}
	if err := ValidateListQuery(ListQuery{Limit: 0}); err != nil {
		t.Errorf("zero limit rejected: %v", err)
	}
	if got := (ListQuery{Limit: MaxListLimit + 50}).Clamped().Limit; got != MaxListLimit {
		t.Errorf("clamp = %d, want %d", got, MaxListLimit)
	}
	if got := (ListQuery{Limit: 10}).Clamped().Limit; got != 10 {
		t.Errorf("small limit changed to %d", got)
	}
	if got := (ListQuery{}).Clamped().Limit; got != 0 {
		t.Errorf("zero limit changed to %d", got)
	}
}

func TestErrorCodeLiteralsMatchWire(t *testing.T) {
	// The kbdoc codes must stay byte-identical to the frozen wire KB error
	// codes so the adapter maps them without translation.
	want := map[ErrorCode]string{
		CodeInvalidParams: "invalid_params",
		CodeNotFound:      "not_found",
		CodeConflict:      "conflict",
		CodeUnavailable:   "kb_unavailable",
	}
	for code, literal := range want {
		if string(code) != literal {
			t.Errorf("code %q != wire literal %q", code, literal)
		}
	}
}

func TestErrorString(t *testing.T) {
	err := invalidField("id", "is required")
	if err.Error() != "kbdoc: invalid_params: id: is required" {
		t.Fatalf("unexpected error text: %q", err.Error())
	}
}

func TestErrorCodeOf(t *testing.T) {
	if got := ErrorCodeOf(ValidateAssetID("")); got != CodeInvalidParams {
		t.Fatalf("ErrorCodeOf(validation) = %q, want %q", got, CodeInvalidParams)
	}
	if got := ErrorCodeOf(errors.New("plain")); got != "" {
		t.Fatalf("ErrorCodeOf(plain error) = %q, want empty", got)
	}
	// The mapping survives wrapping, as an adapter may wrap a validation error.
	wrapped := fmt.Errorf("commit: %w", ValidateBookPatch(BookPatch{Book: "nope"}))
	if got := ErrorCodeOf(wrapped); got != CodeInvalidParams {
		t.Fatalf("ErrorCodeOf(wrapped) = %q, want %q", got, CodeInvalidParams)
	}
}

func TestIdempotencyKeyBound(t *testing.T) {
	c := validCommit()
	c.IdempotencyKey = strings.Repeat("k", MaxIdempotencyKeyLen)
	if err := ValidateCommit(c); err != nil {
		t.Fatalf("key at the limit rejected: %v", err)
	}
}
