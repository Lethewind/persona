package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// itemFiller gives every exported field a value of its own, so that a field that is dropped, renamed or swapped with
// another changes the bytes.
type itemFiller struct {
	t *testing.T
	n int
}

func (f *itemFiller) fill(v reflect.Value, path string) {
	f.n++
	switch v.Interface().(type) {
	case time.Time:
		v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(time.Duration(f.n) * time.Minute)))
		return
	case assistantwire.InboxOffered:
		v.Set(reflect.ValueOf(assistantwire.InboxOfferedTrue))
		return
	case json.RawMessage:
		v.SetBytes(fmt.Appendf(nil, `{"raw":%d}`, f.n))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("%s-%d", path, f.n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(int64(f.n))
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(f.n % 251))
	case reflect.Float64:
		v.SetFloat(float64(f.n) + 0.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		f.fill(v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		f.fill(v.Index(0), path)
		f.fill(v.Index(1), path)
	case reflect.Array:
		for i := range v.Len() {
			f.fill(v.Index(i), path)
		}
	case reflect.Map:
		key, val := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		f.fill(key, path+"-key")
		f.fill(val, path)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, val)
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if field.IsExported() {
				f.fill(v.Field(i), field.Name)
			} else if g, ok := v.Addr().Interface().(*InboxSuggestion); ok && field.Name == "onDemandExtension" {
				// The storage codec also writes these private fields at this position.
				f.fill(reflect.ValueOf(&g.onDemandExtension).Elem(), "OnDemandExtension")
				f.fill(reflect.ValueOf(&g.onDemandExtensionName).Elem(), "OnDemandExtensionName")
			}
		}
	default:
		f.t.Fatalf("%s: the filler has no value for a %s", path, v.Type())
	}
}

// filledItems are items with every stored field set: as filled, and turned to the shapes the list treats apart.
func filledItems(t *testing.T) map[string]*InboxItem {
	filled := func() *InboxItem {
		it := &InboxItem{}
		(&itemFiller{t: t}).fill(reflect.ValueOf(it).Elem(), "item")
		// What only this process knows must reach no output.
		it.externalMoves, it.externalChecking = []assistantwire.ExternalInboxEvent{{Key: "runtime"}}, true
		it.lastText, it.lastTextOf, it.lastMentioned = "runtime", it.Last, true
		it.replyClassifySerial, it.receivedInCollection = 7, true
		it.timing.Queue(it.Last, true)
		a := it.Agent
		a.savingRetry, a.told, a.signaled, a.signaledOf = true, 7, 7, "runtime"
		a.deliveryFails, a.deliveryAfter = 7, time.Unix(7, 0)
		a.turnDraftSeq, a.turnDraftSeqKnown, a.turnDraftSeqFor = 7, true, "runtime"
		for _, at := range it.SuggestionAttempts {
			at.active, at.unresolvedEntityCount, at.hasFrozenTransport = true, 7, true
			at.approvedPayloadHash, at.approvedTransportHash, at.draftPayloadHash = "runtime", "runtime", "runtime"
			at.frozenSendText, at.frozenAuditText, at.frozenRendererVersion = "runtime", "runtime", "runtime"
			at.frozenWireMentions = []connectorwire.OutboundMention{{}}
		}
		return it
	}
	items := map[string]*InboxItem{"filled": filled()}

	open := filled() // an open mail with a reply to confirm, everything about it current
	open.ID, open.Source, open.Kind, open.DoneAt, open.DoneBy, open.MergedInto = "mail:open", "mail", KindMail, nil, "", ""
	open.Connector, open.Tier, open.VisibilityExcluded = nil, TierAction, false
	open.TriagedAt, open.BodyOf, open.ReplyClassifiedOf = open.Last, open.Last, ReplyPolicyContentVersion(open)
	open.ReplyPolicy.ContentVersion = ReplyPolicyContentVersion(open)
	open.Suggestion.Kind, open.Suggestion.Handback, open.Suggestion.Version = SuggestReply, false, 3
	open.SuggestionAttempts[0].Version, open.SuggestionAttempts[0].Status = 3, SuggestionSending
	open.Agent.State = AgentDrafted
	for _, tr := range open.Translations {
		tr.Of = open.Last
	}
	items["open"] = open

	replied := filled() // a done chat, answered in its source
	replied.ID, replied.Source, replied.Kind, replied.DoneBy, replied.MergedInto = "lark:replied", "lark", "dm", "replied", ""
	replied.Mail, replied.Connector = nil, nil
	replied.Chain[1].Kind, replied.Chain[1].At = ChainSelfReplied, *replied.DoneAt
	replied.Suggestion, replied.SuggestionAttempts[1].active, replied.SuggestionAttempts[1].Status = nil, false, SuggestionSending
	items["replied"] = replied
	return items
}

// The bytes of an item in the database, in the list and on its own page, for items with every field set: moving or
// reshaping the record must not change one of them.
func TestInboxItemBytes(t *testing.T) {
	for name, it := range filledItems(t) {
		listed, shown := it.Listed(), it.Shown()
		for _, out := range []struct {
			kind string
			item *InboxItem
		}{{"stored", it}, {"listed", &listed}, {"shown", &shown}} {
			raw, err := json.MarshalIndent(out.item, "", " ")
			if err != nil {
				t.Fatalf("%s %s: %v", name, out.kind, err)
			}
			if bytes.Contains(raw, []byte("runtime")) {
				t.Errorf("%s %s: a value only this process knows is in the output", name, out.kind)
			}
			path := filepath.Join("testdata", "item_bytes", name+"_"+out.kind+".json")
			raw = append(raw, '\n')
			if os.Getenv("UPDATE_GOLDEN") != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, want) {
				t.Errorf("%s %s: the bytes changed:\n%s", name, out.kind, firstDifference(raw, want))
			}
		}
	}
}

func firstDifference(got, want []byte) string {
	g, w := bytes.Split(got, []byte("\n")), bytes.Split(want, []byte("\n"))
	for i := range min(len(g), len(w)) {
		if !bytes.Equal(g[i], w[i]) {
			return fmt.Sprintf("line %d: got  %s\n         want %s", i+1, g[i], w[i])
		}
	}
	return fmt.Sprintf("%d lines, want %d", len(g), len(w))
}
