package hubapi

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ToneCardIDMost is the longest tone card id the ledger keeps, in characters: as long as a tone card's id may be in the
// core (assistantwire.ToneCardID, StyleCardID in schema/extension/style.schema.json).
const ToneCardIDMost = 64

// ToneCardID names the tone (style) card a composing path used for a message it sent as the owner: a core tone card's
// id (assistantwire.ToneCardID) or an extension's own, held to the same length. It is opaque to the ledger.
type ToneCardID string

// String returns the id as it is on the wire.
func (id ToneCardID) String() string { return string(id) }

// Valid reports whether id can be kept: 1 to ToneCardIDMost characters of valid UTF-8, no space at either end, and no
// control, format or line and paragraph separator characters: a bidi override or isolate (a format character) in an id
// shown beside other text could reorder what surrounds it.
func (id ToneCardID) Valid() bool {
	s := string(id)
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > ToneCardIDMost || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// ToneCardVersionMost is the highest tone card version the ledger keeps: the largest whole number JSON carries exactly,
// the bound of the core's tone card revisions (assistantwire.ToneRevisionMost).
const ToneCardVersionMost = 1<<53 - 1

// ToneCardVersion is the version of the tone card a message was composed with (#28305), as the core numbers a card's
// versions (assistantwire.ToneCardVersion, from 1): tone cards change, so the id alone does not say which wording was
// used. 0 is none; a kept one is 1 to ToneCardVersionMost, and only beside a card.
type ToneCardVersion int64

// Valid reports whether v can be kept: 1 to ToneCardVersionMost.
func (v ToneCardVersion) Valid() bool { return v >= 1 && v <= ToneCardVersionMost }

// ToneCardRef is a tone card as a composing path hands it to the ledger: its id and, when known, its version (0: not
// known). The zero ToneCardRef is no card. A composing path that keeps one until its send (an Inbox suggestion, an
// approval card's durable state) keeps it as {id, version}.
type ToneCardRef struct {
	ID      ToneCardID      `json:"id"`
	Version ToneCardVersion `json:"version,omitempty"`
}

// Kept is r as a ledger row keeps it: a card the ledger cannot keep is none, and a version the ledger cannot keep, or
// one without its card, is dropped.
func (r ToneCardRef) Kept() ToneCardRef {
	if !r.ID.Valid() {
		return ToneCardRef{}
	}
	if !r.Version.Valid() {
		r.Version = 0
	}
	return r
}
