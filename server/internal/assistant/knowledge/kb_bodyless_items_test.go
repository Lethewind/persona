package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestKBRPCBodylessItemsVisibilityObservedSinceAndSeen(t *testing.T) {
	hub := newFakeHub()
	hub.grants = map[string]DocGrant{
		"plain":  docGrant{},
		"health": docGrant{categories: []string{"health"}},
		"owner":  docGrant{owner: true},
	}
	s := kbServiceOn(t, hub, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "public", Source: "example", URL: "https://example.com/public", At: at(2), Seen: at(1)},
		{Kind: kb.KindDoc, ID: "health", Source: "example", URL: "https://example.com/health", At: at(5), Seen: base,
			Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}},
		{Kind: kb.KindDoc, ID: "untyped", Source: "example", URL: "https://example.com/untyped", At: at(4), Seen: base, Sensitive: true},
		{Kind: kb.KindDoc, ID: "multi", Source: "example", URL: "https://example.com/multi", At: at(3), Seen: base,
			Tagging: kb.Tagging{SensitiveCategories: []string{"health", "finance"}}},
		{Kind: kb.KindDoc, ID: "seen-later", Source: "example", URL: "https://example.com/seen", At: base, Seen: at(3)},
		{Kind: kb.KindDoc, ID: "at-later", Source: "example", URL: "https://example.com/at", At: at(3).Add(30 * time.Minute), Seen: base},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(ctx context.Context, p assistantwire.KBBodylessItemsParams) (assistantwire.KBBodylessItemsResult, error) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.Request(ctx, assistantwire.MethodKBBodylessItems, raw)
		if !handled {
			t.Fatal("kb.bodyless_items was not handled")
		}
		if err != nil {
			return assistantwire.KBBodylessItemsResult{}, err
		}
		res, ok := out.(assistantwire.KBBodylessItemsResult)
		if !ok {
			t.Fatalf("unexpected result type %T", out)
		}
		return res, nil
	}
	ctx := func(ext string) context.Context {
		return assistantwire.WithEntriesReader(context.Background(), ext)
	}
	ids := func(res assistantwire.KBBodylessItemsResult) map[string]bool {
		got := map[string]bool{}
		for _, item := range res.Items {
			got[item.ID.String()] = true
		}
		return got
	}
	host, err := ask(context.Background(), assistantwire.KBBodylessItemsParams{})
	if err != nil || len(host.Items) != 6 || !ids(host)["health"] {
		t.Fatalf("host backfill saw %v, err = %v; want all six stubs including health", ids(host), err)
	}
	res, err := ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(res)
	if len(got) != 3 || !got["public"] || !got["seen-later"] || !got["at-later"] || got["health"] || got["untyped"] || got["multi"] {
		t.Fatalf("plain extension saw %v, want only public items", got)
	}
	res, err = ask(ctx("health"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if !got["health"] || got["untyped"] || got["multi"] {
		t.Fatalf("health grant saw %v; want health but not untyped or multi-category items", got)
	}
	res, err = ask(ctx("owner"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil || len(res.Items) != 6 {
		t.Fatalf("owner result = %d items, err = %v; want all 6", len(res.Items), err)
	}

	// Visibility is applied before the cap: the newest row is hidden, so the first visible row fills limit=1.
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 1})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID.String() != "at-later" {
		t.Fatalf("limit after filtering = %+v, err = %v; want at-later", res.Items, err)
	}

	boundary := at(3).Format(time.RFC3339)
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: boundary})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if len(got) != 2 || !got["seen-later"] || !got["at-later"] {
		t.Fatalf("observed_since boundary saw %v; want seen-later at equality and at-later", got)
	}
	after := at(3).Add(time.Second).Format(time.RFC3339)
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: after})
	if err != nil {
		t.Fatal(err)
	}
	got = ids(res)
	if len(got) != 1 || !got["at-later"] {
		t.Fatalf("observed_since after seen-later saw %v; want at-later only", got)
	}
	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10, ObservedSince: ""})
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("empty observed_since = %d items, err = %v; want unfiltered behavior", len(res.Items), err)
	}

	_, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{ObservedSince: "not-a-time"})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("invalid observed_since error = %v, want invalid_params", err)
	}

	res, err = ask(ctx("plain"), assistantwire.KBBodylessItemsParams{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range res.Items {
		if item.ID.String() == "seen-later" {
			if item.Seen != at(3).Format(time.RFC3339) || item.At != base.Format(time.RFC3339) {
				t.Fatalf("seen-later times = at %q seen %q; want original at and seen", item.At, item.Seen)
			}
			return
		}
	}
	t.Fatal("seen-later row missing from response")
}

func TestKBRPCListBodylessOnly(t *testing.T) {
	hub := newFakeHub()
	hub.grants = map[string]DocGrant{"plain": docGrant{}}
	s := kbServiceOn(t, hub, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "public-doc", Source: "example", URL: "https://example.com/doc", At: base.Add(2 * time.Hour), Seen: base.Add(time.Hour)},
		{Kind: kb.KindMeeting, ID: "seen-meeting", Source: "example", URL: "https://example.com/minutes", At: base, Seen: base.Add(4 * time.Hour)},
		{Kind: kb.KindDoc, ID: "hidden", Source: "example", URL: "https://example.com/hidden", At: base.Add(5 * time.Hour),
			Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}},
		{Kind: kb.KindDoc, ID: "filled", Source: "example", URL: "https://example.com/filled", Content: "body", At: base.Add(6 * time.Hour)},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(p assistantwire.KBListParams) (assistantwire.KBListResult, error) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		ctx := assistantwire.WithEntriesReader(context.Background(), "plain")
		out, handled, err := s.Request(ctx, assistantwire.MethodKBList, raw)
		if !handled {
			t.Fatal("kb.list was not handled")
		}
		if err != nil {
			return assistantwire.KBListResult{}, err
		}
		return out.(assistantwire.KBListResult), nil
	}
	res, err := ask(assistantwire.KBListParams{BodylessOnly: true, Limit: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if !res.BodylessOnly || res.Total != 2 || len(res.Items) != 2 {
		t.Fatalf("bodyless list = marker %v total %d items %d; want true, 2, 2", res.BodylessOnly, res.Total, len(res.Items))
	}
	for _, en := range res.Items {
		switch en.ID {
		case "seen-meeting":
			if en.Extra != "https://example.com/minutes" || !en.Seen.Equal(base.Add(4*time.Hour)) {
				t.Fatalf("seen meeting entry = %+v, want URL and seen metadata", en)
			}
		case "public-doc":
		default:
			t.Fatalf("unexpected bodyless entry %q", en.ID)
		}
	}
	rawJSON, err := json.Marshal(res)
	if err != nil || !strings.Contains(string(rawJSON), `"tags":[]`) {
		t.Fatalf("bodyless list JSON = %s, err %v; want non-null empty tags", rawJSON, err)
	}
	res, err = ask(assistantwire.KBListParams{BodylessOnly: true, Limit: 2000,
		ObservedSince: base.Add(4 * time.Hour).Format(time.RFC3339)})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "seen-meeting" {
		t.Fatalf("observed_since boundary = %+v, err %v; want only seen-meeting", res, err)
	}
	res, err = ask(assistantwire.KBListParams{Kind: kb.KindDoc, IncludeUntitled: true,
		ObservedSince: base.Add(6 * time.Hour).Format(time.RFC3339)})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "filled" {
		t.Fatalf("ordinary list = %+v, err %v; want filled at equality and no earlier docs", res, err)
	}
	wantInvalid := func(label string, p assistantwire.KBListParams) {
		t.Helper()
		_, err := ask(p)
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
			t.Fatalf("%s error = %v, want invalid_params", label, err)
		}
	}
	wantInvalid("bad observed_since", assistantwire.KBListParams{BodylessOnly: true, ObservedSince: "bad-time"})
	wantInvalid("ordinary limit 201", assistantwire.KBListParams{Kind: kb.KindDoc, Limit: 201})
	wantInvalid("bodyless limit 2001", assistantwire.KBListParams{BodylessOnly: true, Limit: 2001})
	wantInvalid("ordinary missing kind", assistantwire.KBListParams{Limit: 1})
	wantInvalid("non-item bodyless kind", assistantwire.KBListParams{BodylessOnly: true, Kind: kb.KindProject})
	wantInvalid("bodyless body_state", assistantwire.KBListParams{BodylessOnly: true, BodyState: []string{"pending_sync"}})
	wantInvalid("bodyless tag", assistantwire.KBListParams{BodylessOnly: true, Tag: "example"})
	wantInvalid("bodyless since", assistantwire.KBListParams{BodylessOnly: true, Since: base.Format(time.RFC3339)})
	wantInvalid("ordinary exclude_source", assistantwire.KBListParams{Kind: kb.KindDoc, ExcludeSource: "example"})
}

func TestKBRPCBodylessListPagingExclusionAndCanceledContext(t *testing.T) {
	hub := newFakeHub()
	hub.grants = map[string]DocGrant{"plain": docGrant{}}
	s := kbServiceOn(t, hub, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for i := range 4 {
		if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: fmt.Sprintf("visible-%d", i), Source: "example",
			URL: fmt.Sprintf("https://example.com/%d", i), At: base.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "excluded", Source: "skip", URL: "https://example.com/skip", At: base.Add(9 * time.Hour)},
		{Kind: kb.KindDoc, ID: "hidden", Source: "example", URL: "https://example.com/hidden", At: base.Add(10 * time.Hour),
			Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	request := func(ctx context.Context, method string, params any) (any, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.Request(ctx, method, raw)
		if !handled {
			t.Fatalf("%s was not handled", method)
		}
		return out, err
	}
	ctx := assistantwire.WithEntriesReader(context.Background(), "plain")
	firstOut, err := request(ctx, assistantwire.MethodKBList, assistantwire.KBListParams{
		BodylessOnly: true, Limit: 2, Offset: 0, ExcludeSource: "skip"})
	if err != nil {
		t.Fatal(err)
	}
	first := firstOut.(assistantwire.KBListResult)
	if first.Total != 4 || len(first.Items) != 2 || first.NextOffset == nil || *first.NextOffset != 2 {
		t.Fatalf("first page = total %d items %d next %v; want 4, 2, 2", first.Total, len(first.Items), first.NextOffset)
	}
	secondOut, err := request(ctx, assistantwire.MethodKBList, assistantwire.KBListParams{
		BodylessOnly: true, Limit: 2, Offset: 2, ExcludeSource: "skip"})
	if err != nil {
		t.Fatal(err)
	}
	second := secondOut.(assistantwire.KBListResult)
	if second.Total != 4 || len(second.Items) != 2 || second.NextOffset != nil {
		t.Fatalf("second page = total %d items %d next %v; want 4, 2, nil", second.Total, len(second.Items), second.NextOffset)
	}
	if first.Items[0].ID == second.Items[0].ID || first.Items[1].ID == second.Items[1].ID {
		t.Fatal("pages overlapped")
	}

	canceled, cancel := context.WithCancel(context.Background())
	canceled = assistantwire.WithEntriesReader(canceled, "plain")
	cancel()
	if _, err := request(canceled, assistantwire.MethodKBList, assistantwire.KBListParams{BodylessOnly: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled kb.list error = %v, want context.Canceled", err)
	}
	if _, err := request(canceled, assistantwire.MethodKBBodylessItems, assistantwire.KBBodylessItemsParams{Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled internal bodyless error = %v, want context.Canceled", err)
	}
}
