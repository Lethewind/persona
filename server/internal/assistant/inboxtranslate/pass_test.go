package inboxtranslate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The background pass selects a mail and target with one pure rule. These table cases pin every branch of
// MailPassCandidate so the root pass stays a thin book-owner around it; the end-to-end pass behaviour is covered by
// the root's integration tests and their assertions are unchanged.
func TestMailPassCandidate(t *testing.T) {
	const (
		english  = "Can we move the design review to Tuesday afternoon? I'm travelling."
		chinese  = "周四我临时要出差，分享能不能挪到周二下午？"
		japanese = "来週の会議はキャンセルになりました。よろしくお願いします。"
		last     = "rev-7"
		fp       = "model-fp-1"
	)
	current := &assistantwire.InboxTranslation{Of: last, ModelFingerprint: fp}
	staleRevision := &assistantwire.InboxTranslation{Of: "rev-6", ModelFingerprint: fp}
	otherModel := &assistantwire.InboxTranslation{Of: last, ModelFingerprint: "model-fp-2"}

	cases := []struct {
		name         string
		mail         bool
		open         bool
		uidCount     int
		bodyCurrent  bool
		stored       *assistantwire.InboxTranslation
		last         string
		fingerprint  string
		titlePreview string
		target       string
		want         bool
	}{
		{name: "foreign open current mail needs translation", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "not a mail", mail: false, open: true, uidCount: 0, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "closed item", mail: true, open: false, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "no UID yet", mail: true, open: true, uidCount: 0, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "body behind the last revision", mail: true, open: true, uidCount: 3, bodyCurrent: false,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "translation current for revision and model", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: current, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "translation from an older revision is redone", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: staleRevision, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "translation by another model is redone", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: otherModel, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "same script as target", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: chinese, target: "zh-Hans", want: false},
		{name: "Chinese mail is foreign to Japanese", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: chinese, target: "ja", want: true},
		{name: "Japanese mail is foreign to Chinese", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: japanese, target: "zh-Hans", want: true},
		{name: "Japanese mail is same script as Japanese target", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: japanese, target: "ja", want: false},
		{name: "too little text to judge script", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: "OK", target: "zh-Hans", want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := MailPassCandidate(c.mail, c.open, c.uidCount, c.bodyCurrent, c.stored, c.last, c.fingerprint, c.titlePreview, c.target)
			if got != c.want {
				t.Fatalf("MailPassCandidate() = %v, want %v", got, c.want)
			}
		})
	}
}
