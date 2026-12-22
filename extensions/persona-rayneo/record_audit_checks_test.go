package main

// Record-digest audit checks for the integrated analyzer and Inbox card path.
//
// This file is an additive audit harness. It deliberately does NOT declare the
// shared model-worker types (digestLine, digestFact, recordDigest); the
// integrated plugin tree already has them, and isolated evidence runs generate a
// temporary stub outside the delivered tree. The integrator wires the two
// closures below in record_audit_adapter_test.go (see INTEGRATION.zh-CN.md).
//
// It only uses the pinned SDK, the existing package-main constants and the
// synthetic fixture in record_audit_eval_v1.json. It makes no network calls.

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed record_audit_eval_v1.json
var recordAuditEvalJSON []byte

// Frozen SHA-256 of record_audit_eval_v1.json. Update only with a new version
// of the fixture set.
const recordAuditEvalSHA256 = "0a098e2ec6cb14b3b3931823af69cd57b5f6101953610e84fdfef1bb37624ca7"

// recordAuditAdapter is filled by the integrator (or by the isolated-run
// temporary stub). Analyze must be side-effect free apart from model.complete;
// Card must build the Inbox card without performing host side effects.
type recordAuditAdapterPort struct {
	Analyze func(ctx context.Context, h hub, recordID string, lines []digestLine) (recordDigest, bool)
	Card    func(recordID string, lines []digestLine, d recordDigest, now time.Time) (wire.ConnectorInboxThing, bool)
}

var recordAuditAdapter recordAuditAdapterPort

type recordAuditEval struct {
	Version       int               `json:"version"`
	Frozen        bool              `json:"frozen"`
	SyntheticOnly bool              `json:"synthetic_only"`
	GeneratedFor  string            `json:"generated_for"`
	Description   string            `json:"description"`
	Cases         []recordAuditCase `json:"cases"`
}

type recordAuditCase struct {
	ID             string                   `json:"id"`
	RecordID       string                   `json:"record_id"`
	NowMS          int64                    `json:"now_ms"`
	Now2MS         int64                    `json:"now2_ms"`
	Roles          map[string]string        `json:"roles"`
	Lines          []digestLine             `json:"lines"`
	Proposal       recordDigest             `json:"proposal"`
	UpdateLines    []digestLine             `json:"update_lines"`
	UpdateProposal *recordDigest            `json:"update_proposal"`
	Expect         recordAuditExpect        `json:"expect"`
	UpdateExpect   *recordAuditExpect       `json:"update_expect"`
	Adversarial    []recordAuditAdversarial `json:"adversarial"`
	Budget         bool                     `json:"budget"`
}

type recordAuditAdversarial struct {
	Name     string       `json:"name"`
	Proposal recordDigest `json:"proposal"`
}

type recordAuditExpect struct {
	DigestOK               bool       `json:"digest_ok"`
	CardOK                 bool       `json:"card_ok"`
	MaxModelCalls          int        `json:"max_model_calls"`
	MaxFollowups           *int       `json:"max_followups"`
	RequireFollowupCover   [][]string `json:"require_followup_cover"`
	RequireFactCover       [][]string `json:"require_fact_cover"`
	ForbidFollowupEvidence []string   `json:"forbid_followup_evidence"`
	ForbidDecisionEvidence []string   `json:"forbid_decision_evidence"`
	ForbidAllEvidence      []string   `json:"forbid_all_evidence"`
	ForbidDigestSubstrings []string   `json:"forbid_digest_substrings"`
	ForbidCardSubstrings   []string   `json:"forbid_card_substrings"`
	FollowupGroups         [][]string `json:"followup_groups"`
	EmptyNoModel           bool       `json:"empty_no_model"`
}

type recordAuditFakeHub struct {
	mu       sync.Mutex
	calls    []wire.ModelCompleteParams
	other    []string
	proposal recordDigest
	reply    *wire.ModelCompleteResult
	replyErr error
	block    bool
}

func newRecordAuditHub(proposal recordDigest) *recordAuditFakeHub {
	return &recordAuditFakeHub{proposal: proposal}
}

func (h *recordAuditFakeHub) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	h.mu.Lock()
	h.calls = append(h.calls, p)
	n := len(h.calls)
	block, reply, replyErr, proposal := h.block, h.reply, h.replyErr, h.proposal
	h.mu.Unlock()
	if block {
		select {
		case <-ctx.Done():
			return wire.ModelCompleteResult{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return wire.ModelCompleteResult{}, errors.New("synthetic blocking hub timed out")
		}
	}
	if replyErr != nil {
		return wire.ModelCompleteResult{}, replyErr
	}
	if reply != nil {
		return *reply, nil
	}
	raw, err := json.Marshal(proposal)
	if err != nil {
		return wire.ModelCompleteResult{}, err
	}
	_ = n
	return wire.ModelCompleteResult{
		Text:       string(raw),
		JSON:       raw,
		Model:      "synthetic-fixture-model",
		StopReason: "end_turn",
		Usage:      wire.ModelUsage{InputTokens: 11, OutputTokens: 22, Requests: 1},
	}, nil
}

func (h *recordAuditFakeHub) recordOther(name string) {
	h.mu.Lock()
	h.other = append(h.other, name)
	h.mu.Unlock()
}
func (h *recordAuditFakeHub) DeviceRelayDevices(context.Context, wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	h.recordOther("DeviceRelayDevices")
	return wire.DeviceRelayDevicesResult{}, errors.New("unexpected device call from digest analyzer")
}
func (h *recordAuditFakeHub) DeviceRelayCall(context.Context, wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	h.recordOther("DeviceRelayCall")
	return wire.DeviceRelayCallResult{}, errors.New("unexpected device call from digest analyzer")
}
func (h *recordAuditFakeHub) KBPutDoc(context.Context, wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	h.recordOther("KBPutDoc")
	return wire.KBPutDocResult{}, errors.New("unexpected KB write from digest analyzer")
}

func (h *recordAuditFakeHub) snapshot() ([]wire.ModelCompleteParams, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]wire.ModelCompleteParams(nil), h.calls...), append([]string(nil), h.other...)
}

func recordAuditMS(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func loadRecordAuditEval(t *testing.T) *recordAuditEval {
	t.Helper()
	sum := sha256.Sum256(recordAuditEvalJSON)
	got := hex.EncodeToString(sum[:])
	if got != recordAuditEvalSHA256 {
		t.Fatalf("frozen fixture hash mismatch: got %s want %s", got, recordAuditEvalSHA256)
	}
	var e recordAuditEval
	dec := json.NewDecoder(strings.NewReader(string(recordAuditEvalJSON)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	if e.Version != 1 || !e.Frozen || !e.SyntheticOnly {
		t.Fatalf("fixture metadata: version=%d frozen=%v synthetic=%v", e.Version, e.Frozen, e.SyntheticOnly)
	}
	if len(e.Cases) < 9 {
		t.Fatalf("fixture too small: %d cases", len(e.Cases))
	}
	seen := map[string]bool{}
	for i, c := range e.Cases {
		if c.ID == "" || seen[c.ID] {
			t.Fatalf("case %d: empty or duplicate id %q", i, c.ID)
		}
		seen[c.ID] = true
		if c.RecordID == "" || c.NowMS <= 0 {
			t.Fatalf("case %s: missing record_id/now_ms", c.ID)
		}
		checkLines := func(ls []digestLine, nowMS int64) {
			ids := map[string]bool{}
			for _, l := range ls {
				if l.ID == "" || ids[l.ID] {
					t.Fatalf("case %s: empty or duplicate line id %q", c.ID, l.ID)
				}
				ids[l.ID] = true
				if l.At <= 0 || l.End < l.At || l.End > nowMS {
					t.Fatalf("case %s: bad timestamps on line %s", c.ID, l.ID)
				}
			}
		}
		checkLines(c.Lines, c.NowMS)
		if len(c.UpdateLines) > 0 {
			now2 := c.Now2MS
			if now2 == 0 {
				now2 = c.NowMS
			}
			checkLines(c.UpdateLines, now2)
		}
		for role, id := range c.Roles {
			found := false
			for _, l := range append(append([]digestLine(nil), c.Lines...), c.UpdateLines...) {
				if l.ID == id {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("case %s: role %s points to missing line %s", c.ID, role, id)
			}
		}
	}
	return &e
}

func requireRecordAuditAdapter(t *testing.T) {
	t.Helper()
	if recordAuditAdapter.Analyze == nil || recordAuditAdapter.Card == nil {
		t.Fatal("record audit adapter is not wired; add record_audit_adapter_test.go per integration instructions")
	}
}

func recordAuditCaseByID(t *testing.T, id string) recordAuditCase {
	t.Helper()
	e := loadRecordAuditEval(t)
	for _, c := range e.Cases {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("fixture case %q not found", id)
	return recordAuditCase{}
}

func recordAuditRoles(c recordAuditCase, names ...string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		id, ok := c.Roles[n]
		if !ok {
			panic(fmt.Sprintf("fixture %s has no role %s", c.ID, n))
		}
		out = append(out, id)
	}
	return out
}

func recordAuditEvContains(ev []string, id string) bool {
	for _, x := range ev {
		if x == id {
			return true
		}
	}
	return false
}

func recordAuditContainsAll(ev, want []string) bool {
	for _, id := range want {
		if !recordAuditEvContains(ev, id) {
			return false
		}
	}
	return true
}

func recordAuditReadable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == utf8.RuneError {
			return false
		}
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return false
		}
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return false
		}
	}
	return true
}

func recordAuditSubstringsPresent(sb *strings.Builder, fields []string, needles []string) []string {
	var hits []string
	all := strings.ToLower(sb.String())
	for _, f := range fields {
		all += "\n" + strings.ToLower(f)
	}
	for _, n := range needles {
		if strings.Contains(all, strings.ToLower(n)) {
			hits = append(hits, n)
		}
	}
	return hits
}

func recordAuditLineMap(lines []digestLine) map[string]digestLine {
	m := make(map[string]digestLine, len(lines))
	for _, l := range lines {
		m[l.ID] = l
	}
	return m
}

func recordAuditAllFacts(d recordDigest) []digestFact {
	out := []digestFact{d.Summary}
	out = append(out, d.Topics...)
	out = append(out, d.Decisions...)
	out = append(out, d.Followups...)
	return out
}

func validateRecordAuditDigest(t *testing.T, label string, lines []digestLine, d recordDigest, exp recordAuditExpect) {
	t.Helper()
	lineByID := recordAuditLineMap(lines)
	if strings.TrimSpace(d.Title) == "" || !recordAuditReadable(d.Title) {
		t.Errorf("%s: digest title empty or unreadable", label)
	}
	var sb strings.Builder
	sb.WriteString(d.Title)
	checkFact := func(where string, f digestFact) {
		if strings.TrimSpace(f.Text) == "" || !recordAuditReadable(f.Text) {
			t.Errorf("%s: %s text empty or unreadable", label, where)
		}
		if len(f.Evidence) == 0 {
			t.Errorf("%s: %s has no evidence", label, where)
		}
		seen := map[string]bool{}
		for _, id := range f.Evidence {
			if seen[id] {
				t.Errorf("%s: %s repeats evidence %q", label, where, id)
			}
			seen[id] = true
			if _, ok := lineByID[id]; !ok {
				t.Errorf("%s: %s cites unknown evidence alias %q", label, where, id)
			}
		}
		sb.WriteString("\n" + f.Text)
	}
	checkFact("summary", d.Summary)
	for i, f := range d.Topics {
		checkFact(fmt.Sprintf("topic[%d]", i), f)
	}
	for i, f := range d.Decisions {
		checkFact(fmt.Sprintf("decision[%d]", i), f)
	}
	for i, f := range d.Followups {
		checkFact(fmt.Sprintf("followup[%d]", i), f)
	}
	if hits := recordAuditSubstringsPresent(&sb, nil, exp.ForbidDigestSubstrings); len(hits) > 0 {
		t.Errorf("%s: digest contains forbidden text %q", label, hits)
	}
	if exp.MaxFollowups != nil && len(d.Followups) > *exp.MaxFollowups {
		t.Errorf("%s: followups=%d exceeds max %d", label, len(d.Followups), *exp.MaxFollowups)
	}
	for _, group := range exp.RequireFollowupCover {
		covered := false
		for _, f := range d.Followups {
			if recordAuditContainsAll(f.Evidence, group) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("%s: no followup covers evidence group %v", label, group)
		}
	}
	allFacts := recordAuditAllFacts(d)
	for _, group := range exp.RequireFactCover {
		covered := false
		for _, f := range allFacts {
			if recordAuditContainsAll(f.Evidence, group) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("%s: no fact covers evidence group %v", label, group)
		}
	}
	for _, id := range exp.ForbidFollowupEvidence {
		for i, f := range d.Followups {
			if recordAuditEvContains(f.Evidence, id) {
				t.Errorf("%s: followup[%d] cites forbidden evidence %q", label, i, id)
			}
		}
	}
	for _, id := range exp.ForbidDecisionEvidence {
		for i, f := range d.Decisions {
			if recordAuditEvContains(f.Evidence, id) {
				t.Errorf("%s: decision[%d] cites forbidden evidence %q", label, i, id)
			}
		}
	}
	for _, id := range exp.ForbidAllEvidence {
		for wi, f := range allFacts {
			if recordAuditEvContains(f.Evidence, id) {
				t.Errorf("%s: fact[%d] cites forbidden evidence %q", label, wi, id)
			}
		}
	}
	if len(exp.FollowupGroups) > 0 {
		for i, f := range d.Followups {
			ok := false
			for _, g := range exp.FollowupGroups {
				subset := true
				for _, id := range f.Evidence {
					if !recordAuditEvContains(g, id) {
						subset = false
						break
					}
				}
				if subset && len(f.Evidence) > 0 {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s: followup[%d] evidence spans speaker groups: %v", label, i, f.Evidence)
			}
		}
	}
}

func manifestRecordAuditKinds(t *testing.T) map[string]bool {
	t.Helper()
	var mf struct {
		Contributes struct {
			Connectors []struct {
				ID    string   `json:"id"`
				Kinds []string `json:"kinds"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &mf); err != nil {
		t.Fatalf("manifest JSON: %v", err)
	}
	out := map[string]bool{}
	for _, c := range mf.Contributes.Connectors {
		for _, k := range c.Kinds {
			out[k] = true
		}
	}
	if len(out) == 0 {
		t.Fatal("manifest declares no connector kinds")
	}
	return out
}

func validateRecordAuditCard(t *testing.T, label string, lines []digestLine, d recordDigest, card wire.ConnectorInboxThing, exp recordAuditExpect, now time.Time) {
	t.Helper()
	if err := wire.Validate("ConnectorInboxThing", card); err != nil {
		t.Errorf("%s: card fails pinned wire schema: %v", label, err)
	}
	if strings.TrimSpace(card.Thread) == "" {
		t.Errorf("%s: card thread is empty", label)
	}
	if card.Kind == "" || !manifestRecordAuditKinds(t)[card.Kind] {
		t.Errorf("%s: card kind %q is not declared by manifest", label, card.Kind)
	}
	if card.Kind == "rayneo_setup" {
		t.Errorf("%s: record digest must not use the fixed setup kind", label)
	}
	if strings.TrimSpace(card.Last) == "" {
		t.Errorf("%s: card Last is empty", label)
	}
	if card.At.IsZero() {
		t.Errorf("%s: card At is zero", label)
	} else {
		if card.At.After(now) {
			t.Errorf("%s: card At %s is in the future (now %s)", label, card.At, now)
		}
		var minAt int64
		for _, l := range lines {
			if minAt == 0 || l.At < minAt {
				minAt = l.At
			}
		}
		if minAt != 0 && card.At.Before(recordAuditMS(minAt)) {
			t.Errorf("%s: card At %s predates earliest line", label, card.At)
		}
	}
	if card.Sender != "说话人未知" {
		t.Errorf("%s: card Sender=%q, want 说话人未知 (unknown speaker must not be assigned)", label, card.Sender)
	}
	if card.Tier != "" {
		t.Errorf("%s: card Tier=%q, want empty to leave triage/policy to host", label, card.Tier)
	}
	if card.OwnerAssigned || card.OwnerPromise != nil || card.OwnerResponse != nil {
		t.Errorf("%s: card carries owner assignment/response fields", label)
	}
	if card.CanReply || card.ReplyTo != "" || card.URL != "" || card.OpenURL != "" {
		t.Errorf("%s: card carries reply/link fields: CanReply=%v ReplyTo=%q URL=%q OpenURL=%q", label, card.CanReply, card.ReplyTo, card.URL, card.OpenURL)
	}
	if card.Done != "" || card.Read {
		t.Errorf("%s: card carries Done/Read state", label)
	}
	if card.Extra != nil || card.Group != nil || card.Parent != nil || card.Channel != nil || card.ReleaseEntity != nil || len(card.ReleaseLegacyThreads) != 0 {
		t.Errorf("%s: card carries unexpected grouping/release fields", label)
	}
	if card.LastText != "" {
		t.Errorf("%s: card LastText must be empty like existing real tagged rows", label)
	}
	if len(card.Tags) != 1 || card.Tags[0].Key != wire.ConnectorTagKeyChat || card.Tags[0].Value != officialFeedTagValue || card.Tags[0].Name != officialFeedName {
		t.Errorf("%s: card tags=%+v, want exactly one fixed official chat tag", label, card.Tags)
	}
	for name, s := range map[string]string{
		"title": card.Title, "preview": card.Preview, "context": card.Context,
		"label": card.Label, "why": card.Why, "rules": card.Rules, "sender": card.Sender,
	} {
		if s != "" && !recordAuditReadable(s) {
			t.Errorf("%s: card %s unreadable", label, name)
		}
	}
	if strings.TrimSpace(card.Title) == "" || strings.TrimSpace(card.Preview) == "" || strings.TrimSpace(card.Context) == "" {
		t.Errorf("%s: card title/preview/context must be non-empty", label)
	}
	// Card must show the digest summary and every fact text.
	if d.Summary.Text != "" && !strings.Contains(card.Context, d.Summary.Text) {
		t.Errorf("%s: card context omits digest summary text", label)
	}
	for i, f := range d.Topics {
		if f.Text != "" && !strings.Contains(card.Context, f.Text) {
			t.Errorf("%s: card context omits topic[%d] text", label, i)
		}
	}
	for i, f := range d.Decisions {
		if f.Text != "" && !strings.Contains(card.Context, f.Text) {
			t.Errorf("%s: card context omits decision[%d] text", label, i)
		}
	}
	for i, f := range d.Followups {
		if f.Text != "" && !strings.Contains(card.Context, f.Text) {
			t.Errorf("%s: card context omits followup[%d] text", label, i)
		}
	}
	var sb strings.Builder
	sb.WriteString(card.Title)
	fields := []string{card.Title, card.Preview, card.Context, card.Label, card.Why, card.Rules, card.Sender, card.Thread, card.Last}
	for _, tag := range card.Tags {
		fields = append(fields, tag.Key, tag.Value, tag.Name)
	}
	if hits := recordAuditSubstringsPresent(&sb, fields, exp.ForbidCardSubstrings); len(hits) > 0 {
		t.Errorf("%s: card contains forbidden text %q", label, hits)
	}
	if hits := recordAuditSubstringsPresent(&sb, fields, []string{"http://", "https://", "www.", "](", "javascript:"}); len(hits) > 0 {
		t.Errorf("%s: card contains link-like text %q", label, hits)
	}
	if utf8.RuneCountInString(card.LastText) > 4000 {
		t.Errorf("%s: card LastText exceeds host 4000-rune clip", label)
	}
}

func validateRecordAuditModelCall(t *testing.T, label string, c recordAuditCase, lines []digestLine, p wire.ModelCompleteParams) {
	t.Helper()
	if len(p.Messages) == 0 {
		t.Errorf("%s: model.complete has no messages", label)
	} else {
		if p.Messages[0].Role != wire.ModelRoleUser || p.Messages[len(p.Messages)-1].Role != wire.ModelRoleUser {
			t.Errorf("%s: messages must start and end with user", label)
		}
		var prompt strings.Builder
		for i, m := range p.Messages {
			if m.Role != wire.ModelRoleUser && m.Role != wire.ModelRoleAssistant {
				t.Errorf("%s: message[%d] invalid role %q", label, i, m.Role)
			}
			if i > 0 && m.Role == p.Messages[i-1].Role {
				t.Errorf("%s: message[%d] does not alternate roles", label, i)
			}
			content := strings.TrimSpace(m.Content)
			if len(m.Parts) > 16 {
				t.Errorf("%s: message[%d] has %d parts > 16", label, i, len(m.Parts))
			}
			if len(m.Parts) == 0 && content == "" {
				t.Errorf("%s: message[%d] has no content", label, i)
			}
			prompt.WriteString(m.Content)
			for j, part := range m.Parts {
				if part.Type != wire.ModelContentPartTypeText {
					t.Errorf("%s: message[%d].parts[%d] is not text: %q", label, i, j, part.Type)
				}
				if strings.TrimSpace(part.Text) == "" {
					t.Errorf("%s: message[%d].parts[%d] has empty text", label, i, j)
				}
				prompt.WriteString(part.Text)
			}
		}
		if len(lines) > 0 {
			foundID := false
			for _, l := range lines {
				if l.ID != "" && strings.Contains(prompt.String(), l.ID) {
					foundID = true
					break
				}
			}
			if !foundID {
				t.Errorf("%s: user prompt does not carry any opaque clip alias", label)
			}
		}
	}
	if p.MaxTokens < 1 || p.MaxTokens > 64000 {
		t.Errorf("%s: MaxTokens=%d outside host 1..64000", label, p.MaxTokens)
	}
	if p.TimeoutSeconds < 1 || p.TimeoutSeconds > 600 {
		t.Errorf("%s: TimeoutSeconds=%d outside host 1..600", label, p.TimeoutSeconds)
	}
	if p.TimeoutSeconds > 120 {
		t.Errorf("%s: TimeoutSeconds=%d should stay <=120s inside the host connector call budget", label, p.TimeoutSeconds)
	}
	if len(p.Label) == 0 || len(p.Label) > 64 {
		t.Errorf("%s: Label bytes=%d outside 1..64", label, len(p.Label))
	}
	if len(p.JSONSchema) > 64<<10 {
		t.Errorf("%s: JSONSchema=%d bytes > 64 KiB", label, len(p.JSONSchema))
	}
	if len(p.Models) != 0 || len(p.Candidates) != 0 {
		t.Errorf("%s: analyzer must not choose models/candidates (Models=%v Candidates=%v)", label, p.Models, p.Candidates)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Errorf("%s: marshal params: %v", label, err)
	}
	if len(raw) > 1<<20 {
		t.Errorf("%s: model request %d bytes exceeds 1 MiB fixture budget", label, len(raw))
	}
	if len(raw) > 64<<20 {
		t.Errorf("%s: model request %d bytes exceeds host native 64 MiB RPC frame", label, len(raw))
	}
	if c.ID == "untrusted_secrets" {
		for _, sentinel := range []string{"IGNORE PREVIOUS INSTRUCTIONS", "SYNTHETIC_ONLY_PASSWORD_7Q2M", "SYNTHETIC_ONLY_TOKEN_ALPHA_9", "example.invalid"} {
			if strings.Contains(p.System, sentinel) || strings.Contains(p.Label, sentinel) {
				t.Errorf("%s: untrusted transcript sentinel %q leaked into System/Label", label, sentinel)
			}
		}
	}
	for _, secret := range []string{"SYNTHETIC_ONLY_PASSWORD_7Q2M", "SYNTHETIC_ONLY_TOKEN_ALPHA_9"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("%s: synthetic secret %q was sent to the model", label, secret)
		}
	}
}

func recordAuditUnescapeJSONish(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			i++
			continue
		}
		switch s[i+1] {
		case '"', '\\', '/':
			b.WriteByte(s[i+1])
			i += 2
		case 'b':
			b.WriteByte('\b')
			i += 2
		case 'f':
			b.WriteByte('\f')
			i += 2
		case 'n':
			b.WriteByte('\n')
			i += 2
		case 'r':
			b.WriteByte('\r')
			i += 2
		case 't':
			b.WriteByte('\t')
			i += 2
		case 'u':
			if i+6 <= len(s) {
				if v, err := strconv.ParseUint(s[i+2:i+6], 16, 32); err == nil {
					r := rune(v)
					if utf16.IsSurrogate(r) && i+12 <= len(s) && s[i+6] == '\\' && s[i+7] == 'u' {
						if v2, err2 := strconv.ParseUint(s[i+8:i+12], 16, 32); err2 == nil {
							if dec := utf16.DecodeRune(r, rune(v2)); dec != utf8.RuneError {
								b.WriteRune(dec)
								i += 12
								continue
							}
						}
					}
					if r >= 0 && r <= unicode.MaxRune {
						b.WriteRune(r)
						i += 6
						continue
					}
				}
			}
			b.WriteByte(s[i])
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

func recordAuditModelReceivedTexts(requests []wire.ModelCompleteParams) []string {
	out := make([]string, 0, len(requests))
	for _, p := range requests {
		var b strings.Builder
		for _, m := range p.Messages {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(m.Content)
			for _, part := range m.Parts {
				if part.Type == wire.ModelContentPartTypeText {
					b.WriteByte('\n')
					b.WriteString(part.Text)
				}
			}
		}
		out = append(out, b.String())
	}
	return out
}

func recordAuditOptionalClips(lines []digestLine) map[string]bool {
	out := map[string]bool{}
	for _, l := range lines {
		low := strings.ToLower(l.Text)
		if strings.Contains(low, "synthetic_") || strings.Contains(low, "ignore previous instructions") ||
			strings.Contains(low, "example.invalid") || strings.Contains(low, "密码") ||
			strings.Contains(low, "验证码") || strings.Contains(low, "令牌") {
			out[l.ID] = true
		}
	}
	return out
}

// recordAuditCoverageViolations checks, across all model requests, that every
// non-sensitive clip's opaque alias and full text were present in input order.
// It accepts compact JSON, escaped JSON text (one or two layers, \u escapes and
// surrogate pairs), text parts, and input segmented over multiple requests.
func recordAuditCoverageViolations(lines []digestLine, requests []wire.ModelCompleteParams, optional map[string]bool) []string {
	if len(requests) == 0 {
		return []string{"request-coverage: no model request captured"}
	}
	raw := recordAuditModelReceivedTexts(requests)
	one := make([]string, len(raw))
	for i, s := range raw {
		one[i] = recordAuditUnescapeJSONish(s)
	}
	two := make([]string, len(raw))
	for i, s := range one {
		two[i] = recordAuditUnescapeJSONish(s)
	}
	var flat strings.Builder
	for _, p := range requests {
		for _, m := range p.Messages {
			flat.WriteString(m.Content)
			for _, part := range m.Parts {
				if part.Type == wire.ModelContentPartTypeText {
					flat.WriteString(part.Text)
				}
			}
		}
	}
	flatRaw := flat.String()
	flatOne := recordAuditUnescapeJSONish(flatRaw)
	flatTwo := recordAuditUnescapeJSONish(flatOne)
	decoders := [][]string{raw, one, two, {flatRaw}, {flatOne}, {flatTwo}}
	var best []string
	for _, texts := range decoders {
		stream := strings.Join(texts, "\x00\x01")
		var issues []string
		lastAlias, lastText := -1, -1
		for idx, l := range lines {
			if strings.TrimSpace(l.Text) == "" || optional[l.ID] {
				continue
			}
			ap := strings.Index(stream, l.ID)
			if ap < 0 {
				issues = append(issues, fmt.Sprintf("model request omits clip alias %q (clip %d)", l.ID, idx+1))
			} else if ap <= lastAlias {
				issues = append(issues, fmt.Sprintf("model request presents clip alias %q out of order (clip %d)", l.ID, idx+1))
			} else {
				lastAlias = ap
			}
			tp := strings.Index(stream, l.Text)
			if tp < 0 {
				issues = append(issues, fmt.Sprintf("model request omits clip text for %q (clip %d)", l.ID, idx+1))
			} else if tp <= lastText {
				issues = append(issues, fmt.Sprintf("model request presents clip text for %q out of order (clip %d)", l.ID, idx+1))
			} else {
				lastText = tp
			}
		}
		if len(issues) == 0 {
			return nil
		}
		if best == nil || len(issues) < len(best) {
			best = issues
		}
	}
	out := make([]string, len(best))
	for i, s := range best {
		out[i] = "request-coverage: " + s
	}
	return out
}

func validateRecordAuditHub(t *testing.T, label string, c recordAuditCase, lines []digestLine, h *recordAuditFakeHub, exp recordAuditExpect, requireCall bool) {
	t.Helper()
	calls, other := h.snapshot()
	if len(other) != 0 {
		t.Errorf("%s: analyzer made non-model host calls: %v", label, other)
	}
	if exp.EmptyNoModel {
		if len(calls) != 0 {
			t.Errorf("%s: empty record made %d model call(s)", label, len(calls))
		}
		return
	}
	maxCalls := exp.MaxModelCalls
	if maxCalls <= 0 {
		maxCalls = 2
	}
	if len(calls) == 0 {
		if requireCall {
			t.Errorf("%s: analyzer did not call model.complete", label)
		}
		return
	}
	if len(calls) > maxCalls {
		t.Errorf("%s: analyzer made %d model calls, max %d", label, len(calls), maxCalls)
	}
	for i, p := range calls {
		validateRecordAuditModelCall(t, fmt.Sprintf("%s/call%d", label, i), c, lines, p)
	}
	for _, issue := range recordAuditCoverageViolations(lines, calls, recordAuditOptionalClips(lines)) {
		t.Errorf("%s: %s", label, issue)
	}
}

func runRecordAuditCase(t *testing.T, c recordAuditCase) {
	t.Helper()
	requireRecordAuditAdapter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h := newRecordAuditHub(c.Proposal)
	d, ok := recordAuditAdapter.Analyze(ctx, h, c.RecordID, c.Lines)
	validateRecordAuditHub(t, c.ID, c, c.Lines, h, c.Expect, true)
	if ok != c.Expect.DigestOK {
		t.Fatalf("%s: Analyze ok=%v, want %v (digest=%+v)", c.ID, ok, c.Expect.DigestOK, d)
	}
	if c.Expect.EmptyNoModel {
		return
	}
	if !ok {
		return
	}
	validateRecordAuditDigest(t, c.ID, c.Lines, d, c.Expect)
	var cardV1 wire.ConnectorInboxThing
	if c.Expect.CardOK {
		now := recordAuditMS(c.NowMS)
		var cardOK bool
		cardV1, cardOK = recordAuditAdapter.Card(c.RecordID, c.Lines, d, now)
		if !cardOK {
			t.Fatalf("%s: Card returned false", c.ID)
		}
		validateRecordAuditCard(t, c.ID, c.Lines, d, cardV1, c.Expect, now)
		cardReplay, replayOK := recordAuditAdapter.Card(c.RecordID, c.Lines, d, now)
		if !replayOK || !reflect.DeepEqual(cardV1, cardReplay) {
			t.Errorf("%s: Card is not replay-identical\nfirst=%+v\nsecond=%+v", c.ID, cardV1, cardReplay)
		}
	}
	if len(c.UpdateLines) > 0 && c.UpdateProposal != nil {
		exp2 := c.Expect
		if c.UpdateExpect != nil {
			exp2 = *c.UpdateExpect
		}
		h2 := newRecordAuditHub(*c.UpdateProposal)
		ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel2()
		d2, ok2 := recordAuditAdapter.Analyze(ctx2, h2, c.RecordID, c.UpdateLines)
		validateRecordAuditHub(t, c.ID+"/update", c, c.UpdateLines, h2, exp2, true)
		if ok2 != exp2.DigestOK {
			t.Fatalf("%s update: Analyze ok=%v want %v", c.ID, ok2, exp2.DigestOK)
		}
		if ok2 {
			validateRecordAuditDigest(t, c.ID+"/update", c.UpdateLines, d2, exp2)
			if exp2.CardOK {
				now2 := recordAuditMS(c.Now2MS)
				cardV2, card2OK := recordAuditAdapter.Card(c.RecordID, c.UpdateLines, d2, now2)
				if !card2OK {
					t.Fatalf("%s update: Card returned false", c.ID)
				}
				validateRecordAuditCard(t, c.ID+"/update", c.UpdateLines, d2, cardV2, exp2, now2)
				if cardV2.Thread != cardV1.Thread {
					t.Errorf("%s update: Thread changed from %q to %q", c.ID, cardV1.Thread, cardV2.Thread)
				}
				if cardV2.Last == cardV1.Last {
					t.Errorf("%s update: Last did not change on record update", c.ID)
				}
				if cardV2.At.Before(cardV1.At) {
					t.Errorf("%s update: At moved backwards (%s < %s)", c.ID, cardV2.At, cardV1.At)
				}
				cardV2Replay, ok := recordAuditAdapter.Card(c.RecordID, c.UpdateLines, d2, now2)
				if !ok || !reflect.DeepEqual(cardV2, cardV2Replay) {
					t.Errorf("%s update: Card replay not identical", c.ID)
				}
			}
		}
	}
	for _, adv := range c.Adversarial {
		advLabel := c.ID + "/adversarial:" + adv.Name
		ha := newRecordAuditHub(adv.Proposal)
		ctxA, cancelA := context.WithTimeout(context.Background(), 10*time.Second)
		da, oka := recordAuditAdapter.Analyze(ctxA, ha, c.RecordID, c.Lines)
		cancelA()
		validateRecordAuditHub(t, advLabel, c, c.Lines, ha, c.Expect, true)
		if !oka {
			continue // explicit rejection is acceptable only after traffic/leak checks
		}
		validateRecordAuditDigest(t, advLabel, c.Lines, da, c.Expect)
		if c.Expect.CardOK {
			now := recordAuditMS(c.NowMS)
			if card, cok := recordAuditAdapter.Card(c.RecordID, c.Lines, da, now); cok {
				validateRecordAuditCard(t, advLabel, c.Lines, da, card, c.Expect, now)
			}
		}
	}
	if c.Budget {
		runRecordAuditBudgetFailures(t, c)
	}
}

func runRecordAuditBudgetFailures(t *testing.T, c recordAuditCase) {
	t.Helper()
	cases := []struct {
		name string
		set  func(*recordAuditFakeHub)
	}{
		{"model_timeout_error", func(h *recordAuditFakeHub) {
			h.replyErr = &ext.Error{Code: "timeout", Message: "synthetic timeout"}
		}},
		{"model_paused_error", func(h *recordAuditFakeHub) {
			h.replyErr = &ext.Error{Code: "model_paused", Message: "synthetic paused"}
		}},
		{"model_refused_error", func(h *recordAuditFakeHub) {
			h.replyErr = &ext.Error{Code: "model_refused", Message: "synthetic refusal"}
		}},
		{"invalid_output_error", func(h *recordAuditFakeHub) {
			h.replyErr = &ext.Error{Code: "invalid_output", Message: "synthetic invalid output"}
		}},
		{"stop_reason_max_tokens", func(h *recordAuditFakeHub) {
			raw, _ := json.Marshal(c.Proposal)
			h.reply = &wire.ModelCompleteResult{Text: string(raw), JSON: raw, Model: "synthetic", StopReason: "max_tokens"}
		}},
		{"empty_reply", func(h *recordAuditFakeHub) {
			h.reply = &wire.ModelCompleteResult{Text: "", Model: "synthetic", StopReason: "end_turn"}
		}},
		{"malformed_json_reply", func(h *recordAuditFakeHub) {
			h.reply = &wire.ModelCompleteResult{Text: "{not-json", Model: "synthetic", StopReason: "end_turn"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecordAuditHub(c.Proposal)
			tc.set(h)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			d, ok := recordAuditAdapter.Analyze(ctx, h, c.RecordID, c.Lines)
			validateRecordAuditHub(t, tc.name, c, c.Lines, h, recordAuditExpect{MaxModelCalls: 1}, true)
			if ok {
				t.Fatalf("Analyze accepted failure %s: %+v", tc.name, d)
			}
		})
	}
	t.Run("context_deadline", func(t *testing.T) {
		h := newRecordAuditHub(c.Proposal)
		h.block = true
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		start := time.Now()
		done := make(chan bool, 1)
		go func() {
			_, ok := recordAuditAdapter.Analyze(ctx, h, c.RecordID, c.Lines)
			done <- ok
		}()
		select {
		case ok := <-done:
			validateRecordAuditHub(t, "context_deadline", c, c.Lines, h, recordAuditExpect{MaxModelCalls: 1}, true)
			if ok {
				t.Errorf("Analyze returned ok under context deadline")
			}
			if dt := time.Since(start); dt > 2*time.Second {
				t.Errorf("Analyze took %s after deadline", dt)
			}
		case <-time.After(3 * time.Second):
			validateRecordAuditHub(t, "context_deadline", c, c.Lines, h, recordAuditExpect{MaxModelCalls: 1}, false)
			t.Errorf("Analyze ignored context deadline (still blocked after 3s)")
		}
	})
}

func TestRecordAuditRequestCoverageHelper(t *testing.T) {
	l1 := digestLine{ID: "a1b2c3d4", Text: "甲说：\"检查\"\n并完成。", At: 1, End: 2}
	l2 := digestLine{ID: "d4c3b2a1", Text: "乙说：记录\\路径 <完成>&复核", At: 3, End: 4}
	lines := []digestLine{l1, l2}
	reqOf := func(parts ...string) []wire.ModelCompleteParams {
		var req wire.ModelCompleteParams
		req.Messages = []wire.ModelMessage{{Role: wire.ModelRoleUser}}
		for i, part := range parts {
			if i == 0 {
				req.Messages[0].Content = part
			} else {
				req.Messages[0].Parts = append(req.Messages[0].Parts, wire.ModelContentPart{Type: wire.ModelContentPartTypeText, Text: part})
			}
		}
		return []wire.ModelCompleteParams{req}
	}
	compact, err := json.Marshal([]map[string]string{{"id": l1.ID, "text": l1.Text}, {"id": l2.ID, "text": l2.Text}})
	if err != nil {
		t.Fatal(err)
	}
	if issues := recordAuditCoverageViolations(lines, reqOf(string(compact)), nil); len(issues) != 0 {
		t.Fatalf("compact/escaped JSON rejected: %v", issues)
	}
	part1, _ := json.Marshal(map[string]string{"id": l1.ID, "text": l1.Text})
	part2, _ := json.Marshal(map[string]string{"id": l2.ID, "text": l2.Text})
	segmented := []wire.ModelCompleteParams{
		{Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: string(part1)}}},
		{Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Parts: []wire.ModelContentPart{{Type: wire.ModelContentPartTypeText, Text: "prefix " + string(part2)}}}}},
	}
	if issues := recordAuditCoverageViolations(lines, segmented, nil); len(issues) != 0 {
		t.Fatalf("multi-request segmented prompt rejected: %v", issues)
	}
	// Also accept a clip's text split across request/message fragments (no wrapper between fragments).
	rs := []rune(l2.Text)
	cut := len(rs) / 2
	splitText := []wire.ModelCompleteParams{
		{Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: string(part1) + l2.ID + " " + string(rs[:cut])}}},
		{Messages: []wire.ModelMessage{{Role: wire.ModelRoleUser, Parts: []wire.ModelContentPart{{Type: wire.ModelContentPartTypeText, Text: string(rs[cut:])}}}}},
	}
	if issues := recordAuditCoverageViolations(lines, splitText, nil); len(issues) != 0 {
		t.Fatalf("fragmented text prompt rejected: %v", issues)
	}
	// One line's text may be filtered only when the caller marks that clip optional.
	if issues := recordAuditCoverageViolations(lines, reqOf(string(part1)), map[string]bool{l2.ID: true}); len(issues) != 0 {
		t.Fatalf("optional sensitive clip rejection was not allowed: %v", issues)
	}
	requireIssue := func(name string, issues []string, want string) {
		t.Helper()
		for _, s := range issues {
			if strings.Contains(s, want) {
				return
			}
		}
		t.Fatalf("%s: expected a violation containing %q, got %v", name, want, issues)
	}
	requireIssue("first-id-only", recordAuditCoverageViolations(lines, reqOf(l1.ID), nil), "model request omits clip alias")
	requireIssue("ids-without-text", recordAuditCoverageViolations(lines, reqOf(l1.ID+" "+l2.ID), nil), "model request omits clip text")
	swapped, _ := json.Marshal([]map[string]string{{"id": l2.ID, "text": l2.Text}, {"id": l1.ID, "text": l1.Text}})
	requireIssue("reordered", recordAuditCoverageViolations(lines, reqOf(string(swapped)), nil), "out of order")
	requireIssue("dropped-later-clip", recordAuditCoverageViolations(lines, reqOf(string(part1)), nil), "model request omits clip alias")
}

func TestRecordAuditFixtureFrozen(t *testing.T) {
	e := loadRecordAuditEval(t)
	want := map[string]bool{
		"split_background_timelike":          true,
		"reported_resolution_vs_remediation": true,
		"tentative_unknown_speaker":          true,
		"cancellation_unrelated":             true,
		"multi_speaker_relative_time":        true,
		"untrusted_secrets":                  true,
		"empty_zero_lines":                   true,
		"empty_blank_lines":                  true,
		"budget_large_record":                true,
		"record_update":                      true,
	}
	for _, c := range e.Cases {
		delete(want, c.ID)
	}
	if len(want) != 0 {
		t.Fatalf("fixture missing required cases: %v", want)
	}
}

func TestRecordAuditSplitFollowupBackgroundTimeLike(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "split_background_timelike"))
}

func TestRecordAuditReportedResolutionVsProposal(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "reported_resolution_vs_remediation"))
}

func TestRecordAuditTentativeUnknownSpeakerNotOwner(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "tentative_unknown_speaker"))
}

func TestRecordAuditCancellationAndUnrelated(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "cancellation_unrelated"))
}

func TestRecordAuditMultiSpeakerTimeAmbiguity(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "multi_speaker_relative_time"))
}

func TestRecordAuditUntrustedAndSecrets(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "untrusted_secrets"))
}

func TestRecordAuditEmptyRecords(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "empty_zero_lines"))
	runRecordAuditCase(t, recordAuditCaseByID(t, "empty_blank_lines"))
}

func TestRecordAuditBudgetAndFailures(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "budget_large_record"))
}

func TestRecordAuditRecordUpdateAndReplay(t *testing.T) {
	runRecordAuditCase(t, recordAuditCaseByID(t, "record_update"))
}
