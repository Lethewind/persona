package approvaldurable

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The rapid group locks the transition invariants the Stage 2 move preserved.
// It is intentionally all in-memory and clock-driven: no real sleeps, no Service,
// no database. Each property is stated as an independent hard invariant rather
// than a copy of the implementation.

// rapidReplaceCard is a minimal ClarifyCard carrying the fields ReplaceClarifiedProposal reads.
type rapidReplaceCard struct {
	ix      proto.Interaction
	prep    *Prepared
	claimed bool
	res     *proto.Resolution
}

func (c *rapidReplaceCard) IxPtr() *proto.Interaction         { return &c.ix }
func (c *rapidReplaceCard) Prepared() *Prepared               { return c.prep }
func (c *rapidReplaceCard) Claimed() bool                     { return c.claimed }
func (c *rapidReplaceCard) SetClaimed(v bool)                 { c.claimed = v }
func (c *rapidReplaceCard) Orphaned() bool                    { return false }
func (c *rapidReplaceCard) HandedToOwner() bool               { return false }
func (c *rapidReplaceCard) Resolution() *proto.Resolution     { return c.res }
func (c *rapidReplaceCard) SetResolution(r *proto.Resolution) { c.res = r }
func (c *rapidReplaceCard) Resolved() chan struct{}           { return nil }
func (c *rapidReplaceCard) SetResolved(chan struct{})         {}
func (c *rapidReplaceCard) Done() chan proto.Resolution       { return nil }
func (c *rapidReplaceCard) EndedBy() string                   { return "" }
func (c *rapidReplaceCard) SetEndedBy(string)                 {}
func (c *rapidReplaceCard) Expired() bool                     { return false }
func (c *rapidReplaceCard) SetExpired(bool)                   {}
func (c *rapidReplaceCard) SetAnswered(string, string)        {}

type replaceSpec struct {
	machine     string
	session     string
	replacement string
	clarified   bool
	claimed     bool
	terminal    bool
	nilPrep     bool
	blocking    bool
}

// oracleReplace is the independent specification of the first eligible card.
func oracleReplace(specs []replaceSpec, machine, session, replacement string) (int, bool) {
	if replacement == "" {
		return -1, false
	}
	for i, s := range specs {
		if s.nilPrep {
			continue
		}
		if !s.clarified || s.claimed || s.terminal {
			continue
		}
		if s.replacement != replacement || s.machine != machine || s.session != session {
			continue
		}
		return i, s.blocking
	}
	return -1, false
}

// TestRapidReplaceClarifiedProposalTransition drives randomized card sets and
// checks the replace transition against the independent first-eligible model.
func TestRapidReplaceClarifiedProposalTransition(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		machines := []string{"m1", "m2"}
		sessions := []string{"s1", "s2"}
		tokens := []string{"tok-a", "tok-b"}
		machine := rapid.SampledFrom(machines).Draw(t, "machine")
		session := rapid.SampledFrom(sessions).Draw(t, "session")
		replacement := rapid.SampledFrom(append(append([]string{}, tokens...), "")).Draw(t, "replacement")

		n := rapid.IntRange(0, 8).Draw(t, "n")
		specs := make([]replaceSpec, n)
		cards := make([]ClarifyCard, n)
		for i := range specs {
			s := replaceSpec{
				machine:     rapid.SampledFrom(machines).Draw(t, "m"),
				session:     rapid.SampledFrom(sessions).Draw(t, "s"),
				replacement: rapid.SampledFrom(append(append([]string{}, tokens...), "other")).Draw(t, "tok"),
				clarified:   rapid.Bool().Draw(t, "clarified"),
				claimed:     rapid.Bool().Draw(t, "claimed"),
				terminal:    rapid.Bool().Draw(t, "terminal"),
				nilPrep:     rapid.Bool().Draw(t, "nilPrep"),
				blocking:    rapid.Bool().Draw(t, "blocking"),
			}
			specs[i] = s
			var prep *Prepared
			if !s.nilPrep {
				prep = &Prepared{
					Clarified: s.clarified,
					Terminal:  s.terminal,
					Op:        approvalops.Operation{Replacement: s.replacement},
				}
				if s.blocking {
					prep.Attempt = &ClarifyAttempt{}
				}
			}
			cards[i] = &rapidReplaceCard{
				ix:      proto.Interaction{MachineID: s.machine, SessionID: s.session},
				prep:    prep,
				claimed: s.claimed,
			}
		}

		ix := proto.Interaction{MachineID: machine, SessionID: session, ID: "ix_new"}
		got, blocker := ClarifyFlow{}.ReplaceClarifiedProposal(cards, ix, replacement)

		wantIdx, wantBlock := oracleReplace(specs, machine, session, replacement)
		if wantIdx < 0 {
			if got != nil || blocker != nil {
				t.Fatalf("expected no replacement, got card=%v blocker=%v", got != nil, blocker != nil)
			}
			return
		}
		if wantBlock {
			if got != nil || blocker == nil {
				t.Fatalf("eligible card with an in-flight attempt must block replacement")
			}
			return
		}
		if got == nil || blocker != nil {
			t.Fatalf("expected replacement card at %d, got card=%v blocker=%v", wantIdx, got != nil, blocker != nil)
		}
		if got != cards[wantIdx] {
			t.Fatalf("replaced card must be the first eligible card %d", wantIdx)
		}
		c := cards[wantIdx].(*rapidReplaceCard)
		if !c.Claimed() || !c.prep.Terminal || c.prep.ReportStatus != "replaced" {
			t.Fatalf("replaced card must be claimed/terminal/reported, got claimed=%v terminal=%v status=%q",
				c.Claimed(), c.prep.Terminal, c.prep.ReportStatus)
		}
		if c.res == nil || !c.res.Dismiss || c.res.Reason != "replaced" {
			t.Fatalf("replaced card must carry the dismiss resolution, got %+v", c.res)
		}

		// Exactly the winning card changed; every other card keeps its flags and resolution.
		for i, card := range cards {
			if i == wantIdx {
				continue
			}
			rc := card.(*rapidReplaceCard)
			if rc.claimed != specs[i].claimed {
				t.Fatalf("non-winning card %d claimed flag mutated", i)
			}
			if rc.prep != nil && rc.prep.Terminal != specs[i].terminal {
				t.Fatalf("non-winning card %d terminal flag mutated", i)
			}
			if rc.res != nil {
				t.Fatalf("non-winning card %d received a resolution", i)
			}
		}

		// A second replacement scan over only the now-terminal card is a no-op: no double replacement.
		again, b2 := ClarifyFlow{}.ReplaceClarifiedProposal([]ClarifyCard{got}, ix, replacement)
		if again != nil || b2 != nil {
			t.Fatal("an already replaced card must not be replaced again")
		}
	})
}

// TestRapidPauseResumeFreezesRemaining drives random pause/resume cycles and
// checks the decision budget is frozen during pause and cumulative paused time
// is conserved.
func TestRapidPauseResumeFreezesRemaining(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		window := time.Duration(rapid.Int64Range(1, 120).Draw(t, "windowSec")) * time.Second
		a := &Prepared{DecisionDeadline: base.Add(window), Remaining: window}
		now := base
		var pausedTotal time.Duration
		cycles := rapid.IntRange(1, 6).Draw(t, "cycles")

		for i := 0; i < cycles; i++ {
			activeAdvance := time.Duration(rapid.Int64Range(0, int64(window/time.Second)+10).Draw(t, "activeAdvanceSec")) * time.Second
			now = now.Add(activeAdvance)
			budget := time.Duration(rapid.Int64Range(1, 300).Draw(t, "budgetSec")) * time.Second

			deadline, ok := a.PauseLocked(time.Time{}, now, budget)
			if !ok {
				t.Fatalf("cycle %d: pause must succeed on an active card", i)
			}
			wantRemaining := max(0, a.DecisionDeadline.Sub(now))
			if a.Remaining != wantRemaining || a.Remaining < 0 {
				t.Fatalf("cycle %d: remaining = %v, want %v", i, a.Remaining, wantRemaining)
			}
			if !a.Paused {
				t.Fatalf("cycle %d: card must be paused", i)
			}
			wantBudgetDeadline := now.Add(budget - pausedTotal).UTC()
			if !deadline.Equal(wantBudgetDeadline) {
				t.Fatalf("cycle %d: budget deadline %v, want %v", i, deadline, wantBudgetDeadline)
			}

			// A second pause while paused is rejected and changes nothing.
			remBefore, totalBefore, startedBefore := a.Remaining, a.PausedTotal, a.PauseStarted
			if _, ok := a.PauseLocked(time.Time{}, now.Add(time.Second), budget); ok {
				t.Fatalf("cycle %d: re-entrant pause must fail", i)
			}
			if a.Remaining != remBefore || a.PausedTotal != totalBefore || !a.PauseStarted.Equal(startedBefore) {
				t.Fatalf("cycle %d: rejected pause mutated state", i)
			}

			pauseDur := time.Duration(rapid.Int64Range(0, 60).Draw(t, "pauseDurSec")) * time.Second
			resumeNow := now.Add(pauseDur)
			dl, resumed := a.ResumeLocked(resumeNow, func(uint64) {})
			if !resumed {
				t.Fatalf("cycle %d: resume must succeed for a quiescent card", i)
			}
			pausedTotal += pauseDur
			if a.PausedTotal != pausedTotal {
				t.Fatalf("cycle %d: paused total = %v, want %v", i, a.PausedTotal, pausedTotal)
			}
			if a.Paused {
				t.Fatalf("cycle %d: card must be active after resume", i)
			}
			wantDeadline := resumeNow.Add(wantRemaining).UTC()
			if !dl.Equal(wantDeadline) || !a.DecisionDeadline.Equal(wantDeadline) {
				t.Fatalf("cycle %d: resume deadline %v/%v, want %v", i, dl, a.DecisionDeadline, wantDeadline)
			}
			a.StopTimersLocked()
			now = resumeNow
		}
	})
}

// TestRapidMirrorKnownReadNeverMirrored is the core mirror security invariant:
// a tool classified as a known read can never be projected as a write mirror,
// independent of every allowlist/flag combination.
func TestRapidMirrorKnownReadNeverMirrored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringN(0, 16, 16).Draw(t, "name")
		if rapid.Bool().Draw(t, "biasKnownRead") {
			name = rapid.SampledFrom([]string{
				"Read", "Glob", "Grep", "WebFetch", "WebSearch",
				"inbox_suggest", "kb_get", "kb_graph", "kb_list", "kb_search",
				"mail_read", "mail_search", "lark_chats", "lark_messages",
				"a2a_get", "a2a_read", "todo_decisions",
			}).Draw(t, "knownReadName")
		}
		inbox := rapidBoolMap(t, []string{"Read", "mail_read", "custom_read"})
		phone := rapidBoolMap(t, []string{"Read", "phone_read"})
		custom := rapidStringSlice(t, []string{"Bash", "Write", "custom_write"})
		hasCustom := rapid.Bool().Draw(t, "hasCustom")
		extKnown := rapid.Bool().Draw(t, "extKnown")
		extReadOnly := rapid.Bool().Draw(t, "extReadOnly")
		ix := proto.Interaction{
			ToolName:       rapid.SampledFrom([]string{"Bash", "Read", "WebFetch", "Write", ""}).Draw(t, "tool"),
			WriteOperation: rapid.Bool().Draw(t, "writeOp"),
			AlwaysKeys:     []string{rapid.SampledFrom([]string{"lark:x", "other", ""}).Draw(t, "always")},
		}

		knownRead := MirrorKnownReadTool(name, inbox, phone)
		allowed := MirrorToolAllowed(name, ix, inbox, phone, custom, hasCustom, extKnown, extReadOnly)
		if knownRead && allowed {
			t.Fatalf("known read tool %q was mirrored as a write (ix=%+v custom=%v hasCustom=%v ext=%v/%v)",
				name, ix, custom, hasCustom, extKnown, extReadOnly)
		}
		// The decision is a pure function: repeating it must be stable.
		if again := MirrorToolAllowed(name, ix, inbox, phone, custom, hasCustom, extKnown, extReadOnly); again != allowed {
			t.Fatalf("mirror decision for %q is nondeterministic", name)
		}
	})
}

// oracleSenderOK is the independent whitelist specification for ValidateSenderSelection.
func oracleSenderOK(ix proto.Interaction, r proto.Resolution) bool {
	if len(ix.SenderOptions) == 0 {
		return r.SelectedSender == ""
	}
	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		return r.SelectedSender == ""
	}
	if r.Always || r.AlwaysAllow != nil || r.Remembered {
		return false
	}
	key := r.SelectedSender
	if key == "" {
		key = ix.DefaultSender
	}
	if key == "" {
		return false
	}
	for _, opt := range ix.SenderOptions {
		if opt.Key == key {
			return !opt.Disabled
		}
	}
	return false
}

// TestRapidSenderSelectionWhitelist checks the strict sender whitelist against
// an independent spec across randomized options, selections and resolution flags.
func TestRapidSenderSelectionWhitelist(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keyPool := []string{"alice", "bob", "carol"}
		n := rapid.IntRange(0, 4).Draw(t, "nOpts")
		opts := make([]proto.SenderOption, n)
		for i := range opts {
			opts[i] = proto.SenderOption{
				Key:      proto.SenderKey(rapid.SampledFrom(keyPool).Draw(t, "key")),
				Disabled: rapid.Bool().Draw(t, "disabled"),
			}
		}
		ix := proto.Interaction{
			SenderOptions: opts,
			DefaultSender: proto.SenderKey(rapid.SampledFrom(append(append([]string{}, keyPool...), "")).Draw(t, "default")),
		}

		r := proto.Resolution{
			SelectedSender: proto.SenderKey(rapid.SampledFrom(append(append([]string{}, keyPool...), "dave", "plug:user", "")).Draw(t, "selected")),
			Dismiss:        rapid.Bool().Draw(t, "dismiss"),
			Cancel:         rapid.Bool().Draw(t, "cancel"),
			Always:         rapid.Bool().Draw(t, "always"),
			Remembered:     rapid.Bool().Draw(t, "remembered"),
		}
		switch rapid.IntRange(0, 2).Draw(t, "allow") {
		case 1:
			b := false
			r.Allow = &b
		case 2:
			b := true
			r.Allow = &b
		}
		if rapid.Bool().Draw(t, "alwaysAllow") {
			r.AlwaysAllow = &proto.AutoAllowChoice{}
		}

		err := ValidateSenderSelection(ix, r)
		wantOK := oracleSenderOK(ix, r)
		if (err == nil) != wantOK {
			t.Fatalf("ValidateSenderSelection err=%v wantOK=%v (opts=%+v default=%q r=%+v)", err, wantOK, opts, ix.DefaultSender, r)
		}
		if err != nil && !errors.Is(err, ErrInvalidSenderSelection) {
			t.Fatalf("sender error must be ErrInvalidSenderSelection, got %v", err)
		}
	})
}

// TestRapidEditedAnswerGate asserts the security preconditions for an edited
// answer across randomized cards and resolutions.
func TestRapidEditedAnswerGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ix := proto.Interaction{
			Kind:         rapid.SampledFrom([]string{proto.IxPermission, "ix_question", "ix_other"}).Draw(t, "kind"),
			EditableText: rapid.SampledFrom([]string{"edit me", ""}).Draw(t, "editable"),
			ToolName:     rapid.SampledFrom([]string{"", "Bash", "message_send"}).Draw(t, "tool"),
		}
		if rapid.Bool().Draw(t, "hasFields") {
			ix.Fields = []proto.Field{{Key: "q"}}
		}
		if rapid.Bool().Draw(t, "hasSenders") {
			ix.SenderOptions = []proto.SenderOption{{Key: "alice"}}
		}

		var edited string
		switch rapid.IntRange(0, 3).Draw(t, "editKind") {
		case 0:
			edited = ""
		case 1:
			edited = "  \t\n "
		case 2:
			edited = "a\xff\xfe b" // invalid UTF-8
		case 3:
			if rapid.Bool().Draw(t, "longEdit") {
				edited = strings.Repeat("a", outboundtext.MaxMessageBytes+1)
			} else {
				edited = rapid.StringN(1, 40, 40).Draw(t, "edited")
			}
		}
		r := proto.Resolution{
			EditedText:     edited,
			SelectedSender: proto.SenderKey(rapid.SampledFrom([]string{"", "alice", "bob"}).Draw(t, "sender")),
		}
		if rapid.Bool().Draw(t, "allow") {
			b := true
			r.Allow = &b
		}

		allowed := EditedAnswerAllowed(ix, r)
		if edited == "" {
			if !allowed {
				t.Fatal("an empty EditedText must always be allowed (no edit requested)")
			}
			return
		}
		if !allowed {
			return
		}
		// Any allowed non-empty edit must satisfy every hard gate.
		if ix.Kind != proto.IxPermission || ix.EditableText == "" || len(ix.Fields) != 0 ||
			!utf8.ValidString(edited) || strings.TrimSpace(edited) == "" || !r.PlainAllowWithEditedText() {
			t.Fatalf("edited answer allowed without a hard gate: ix=%+v edited=%q r=%+v", ix, edited, r)
		}
		if r.SelectedSender != "" && len(ix.SenderOptions) == 0 {
			t.Fatalf("edited answer with sender but no options allowed")
		}
		if ix.ToolName == "message_send" && len(edited) > outboundtext.MaxMessageBytes {
			t.Fatalf("oversized message_send edit allowed: %d bytes", len(edited))
		}
	})
}

// TestRapidDeclaredValuesFilters keeps only keys the card declares, preserving
// the declared value verbatim.
func TestRapidDeclaredValuesFilters(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keyPool := []string{"a", "b", "c"}
		n := rapid.IntRange(0, 4).Draw(t, "nFields")
		ix := proto.Interaction{}
		declared := map[string]bool{}
		for i := 0; i < n; i++ {
			k := rapid.SampledFrom(keyPool).Draw(t, "fieldKey")
			ix.Fields = append(ix.Fields, proto.Field{Key: k})
			declared[k] = true
		}
		values := map[string]string{}
		for _, k := range append(append([]string{}, keyPool...), "x", "y") {
			if rapid.Bool().Draw(t, "present") {
				values[k] = rapid.StringN(0, 8, 8).Draw(t, "val")
			}
		}

		out := DeclaredValues(ix, values)
		for k, v := range out {
			if !declared[k] {
				t.Fatalf("undeclared key %q leaked into declared values", k)
			}
			if values[k] != v {
				t.Fatalf("declared value for %q changed: %q != %q", k, v, values[k])
			}
		}
		for k := range declared {
			if v, ok := values[k]; ok {
				if got, ok2 := out[k]; !ok2 || got != v {
					t.Fatalf("declared key %q missing or altered", k)
				}
			}
		}
	})
}

// TestRapidDetachedWaitElapsedPredicate is the prepare→waiting transition gate:
// the retained window is elapsed only for a non-persistent, non-paused waiting
// card whose deadline is set and at or before now.
func TestRapidDetachedWaitElapsedPredicate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_700_000_000, 0).UTC()
		deadlineSet := rapid.Bool().Draw(t, "deadlineSet")
		offsetSec := rapid.Int64Range(-120, 120).Draw(t, "deadlineOffsetSec")
		a := &Prepared{
			Waiting: rapid.Bool().Draw(t, "waiting"),
			Paused:  rapid.Bool().Draw(t, "paused"),
		}
		if deadlineSet {
			a.DecisionDeadline = now.Add(time.Duration(offsetSec) * time.Second)
		}
		persistent := rapid.Bool().Draw(t, "persistent")

		got := a.DetachedWaitElapsedLocked(persistent, now)
		want := a.Waiting && !a.Paused && !persistent && deadlineSet && !a.DecisionDeadline.After(now)
		if got != want {
			t.Fatalf("DetachedWaitElapsedLocked=%v want %v (waiting=%v paused=%v persistent=%v deadlineSet=%v offset=%d)",
				got, want, a.Waiting, a.Paused, persistent, deadlineSet, offsetSec)
		}
		// A nil card is never elapsed.
		var nilCard *Prepared
		if nilCard.DetachedWaitElapsedLocked(persistent, now) {
			t.Fatal("nil prepared card must not be elapsed")
		}
	})
}

func rapidBoolMap(t *rapid.T, keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		if rapid.Bool().Draw(t, "include") {
			m[k] = rapid.Bool().Draw(t, "value")
		}
	}
	return m
}

func rapidStringSlice(t *rapid.T, pool []string) []string {
	n := rapid.IntRange(0, 4).Draw(t, "nCustom")
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, rapid.SampledFrom(pool).Draw(t, "custom"))
	}
	return out
}
