package hubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func oracleDecodeItemsPage(body []byte, limit int64) (items []hubItem, moreAfter, more bool, readBytes int, err error) {
	raw, err := io.ReadAll(io.LimitReader(bytes.NewReader(body), limit))
	if err != nil {
		return nil, false, false, 0, err
	}
	var env struct {
		Items     []hubItem `json:"items"`
		MoreAfter bool      `json:"more_after"`
		More      bool      `json:"more"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, false, false, len(raw), err
	}
	return env.Items, env.MoreAfter, env.More, len(raw), nil
}

func TestHTTPItemsDecodeAndErrorParity(t *testing.T) {
	invalidUTF8Body := append(
		[]byte(`{"items":[{"id":"u1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"orchard `),
		0xff, 0xfe,
	)
	invalidUTF8Body = append(invalidUTF8Body, []byte(` note"}],"more_after":false}`)...)

	cases := []struct {
		name          string
		pages         [][]byte
		wantErr       bool
		wantErrSubstr string
		wantSyntaxErr bool
		wantPages     int
		wantTruncated bool
		wantLen       int
		checkItems    func(t *testing.T, items []Item)
	}{
		{
			name: "case_insensitive_and_unicode_folded_keys",
			pages: [][]byte{
				[]byte(`{"Items":[{"id":"u1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"Check orchard pump"}],"MORE_AFTER":true}`),
				[]byte("{\"item\u017f\":[{\"id\":\"a2\",\"seq\":2,\"ts\":\"2026-08-15T09:00:02Z\",\"role\":\"assistant\",\"kind\":\"text\",\"text\":\"Pump ok\"}],\"more_after\":false}"),
			},
			wantPages: 2,
			wantLen:   2,
			checkItems: func(t *testing.T, items []Item) {
				if items[0].ID != "u1" || items[0].Kind != KindUser || items[0].Text != "Check orchard pump" {
					t.Fatalf("items[0] = %+v", items[0])
				}
				if items[1].ID != "a2" || items[1].Kind != KindAgent || items[1].Text != "Pump ok" {
					t.Fatalf("items[1] = %+v", items[1])
				}
			},
		},
		{
			name: "duplicate_top_level_items_key_last_wins",
			pages: [][]byte{
				[]byte(`{"items":[{"id":"first","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"stale"}],"items":[{"id":"second","seq":2,"ts":"2026-08-15T09:00:02Z","role":"user","kind":"text","text":"winner"}],"more_after":false}`),
			},
			wantPages: 1,
			wantLen:   1,
			checkItems: func(t *testing.T, items []Item) {
				if items[0].ID != "second" || items[0].Seq != 2 || items[0].Text != "winner" {
					t.Fatalf("items[0] = %+v, want second/2/winner", items[0])
				}
			},
		},
		{
			name: "duplicate_items_key_overwritten_by_null",
			pages: [][]byte{
				[]byte(`{"items":[{"id":"a1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"dropped"}],"items":null,"more_after":true}`),
			},
			wantPages:     1,
			wantTruncated: true,
			wantLen:       0,
		},
		{
			name: "field_type_mismatch_items_object",
			pages: [][]byte{
				[]byte(`{"items":{}}`),
			},
			wantErr: true,
		},
		{
			name: "field_type_mismatch_items_string",
			pages: [][]byte{
				[]byte(`{"items":"bad"}`),
			},
			wantErr: true,
		},
		{
			name: "field_type_mismatch_more_after",
			pages: [][]byte{
				[]byte(`{"items":[],"more_after":"yes"}`),
			},
			wantErr: true,
		},
		{
			name: "top_level_null",
			pages: [][]byte{
				[]byte(`null`),
			},
			wantPages: 1,
			wantLen:   0,
		},
		{
			name: "type_error_before_truncation_reports_syntax_error",
			pages: [][]byte{
				[]byte(`{"items":[{"id":"x","seq":"not-an-int","ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"hi"}`),
			},
			wantErr:       true,
			wantSyntaxErr: true,
		},
		{
			name: "truncated_body",
			pages: [][]byte{
				[]byte(`{"items":[{"id":"u1","seq":1`),
			},
			wantErr:       true,
			wantErrSubstr: "unexpected end of JSON input",
			wantSyntaxErr: true,
		},
		{
			name: "trailing_garbage_token",
			pages: [][]byte{
				[]byte(`{"items":[],"more_after":false} x`),
			},
			wantErr:       true,
			wantSyntaxErr: true,
		},
		{
			name: "trailing_second_json_value",
			pages: [][]byte{
				[]byte(`{"items":[],"more_after":false}{"items":[]}`),
			},
			wantErr:       true,
			wantSyntaxErr: true,
		},
		{
			name: "empty_body",
			pages: [][]byte{
				[]byte(``),
			},
			wantErr:       true,
			wantSyntaxErr: true,
		},
		{
			name: "empty_object",
			pages: [][]byte{
				[]byte(`{}`),
			},
			wantPages: 1,
			wantLen:   0,
		},
		{
			name: "empty_items_array",
			pages: [][]byte{
				[]byte(`{"items":[],"more_after":false}`),
			},
			wantPages: 1,
			wantLen:   0,
		},
		{
			name: "null_item_element",
			pages: [][]byte{
				[]byte(`{"items":[null],"more_after":false}`),
			},
			wantPages: 1,
			wantLen:   1,
			checkItems: func(t *testing.T, items []Item) {
				if items[0].Seq != 0 || items[0].Kind != KindNotice {
					t.Fatalf("items[0] = %+v, want seq=0 kind=notice", items[0])
				}
			},
		},
		{
			name: "invalid_utf8_replaced_with_fffd",
			pages: [][]byte{
				invalidUTF8Body,
			},
			wantPages: 1,
			wantLen:   1,
			checkItems: func(t *testing.T, items []Item) {
				if items[0].Text != "orchard \ufffd\ufffd note" {
					t.Fatalf("items[0].Text = %q, want %q", items[0].Text, "orchard \ufffd\ufffd note")
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reqIdx atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				idx := int(reqIdx.Add(1) - 1)
				if idx >= len(tc.pages) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(tc.pages[idx])
			}))
			t.Cleanup(srv.Close)

			h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
			got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})

			var oracleRawItems []hubItem
			var oracleErr error
			oracleBytes := 0
			for _, p := range tc.pages {
				rawItems, _, _, n, oerr := oracleDecodeItemsPage(p, maxResponseBytes)
				oracleBytes += n
				if oerr != nil {
					oracleErr = oerr
					break
				}
				oracleRawItems = append(oracleRawItems, rawItems...)
			}

			if h.Read("items") != oracleBytes {
				t.Fatalf("h.Read(items) = %d, want %d", h.Read("items"), oracleBytes)
			}

			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (page=%+v)", got)
				}
				if oracleErr == nil {
					t.Fatalf("oracle returned nil error while target returned %v", err)
				}
				if err.Error() != oracleErr.Error() {
					t.Fatalf("error text mismatch:\n got: %q\nwant: %q", err.Error(), oracleErr.Error())
				}
				if tc.wantErrSubstr != "" && !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSubstr)
				}
				if tc.wantSyntaxErr {
					var syn *json.SyntaxError
					if !errors.As(err, &syn) {
						t.Fatalf("err type = %T (%v), want *json.SyntaxError", err, err)
					}
				}
				if got.Pages != tc.wantPages {
					t.Fatalf("got.Pages = %d, want %d", got.Pages, tc.wantPages)
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if oracleErr != nil {
				t.Fatalf("unexpected oracle error: %v", oracleErr)
			}
			if got.Pages != tc.wantPages {
				t.Fatalf("got.Pages = %d, want %d", got.Pages, tc.wantPages)
			}
			if got.Truncated != tc.wantTruncated {
				t.Fatalf("got.Truncated = %v, want %v", got.Truncated, tc.wantTruncated)
			}
			if len(got.Items) != tc.wantLen {
				t.Fatalf("len(got.Items) = %d, want %d (items=%+v)", len(got.Items), tc.wantLen, got.Items)
			}
			wantFolded := FoldWork(decodeExpectedRawItems(oracleRawItems), true)
			if !reflect.DeepEqual(got.Items, wantFolded) {
				t.Fatalf("folded items mismatch:\n got: %+v\nwant: %+v", got.Items, wantFolded)
			}
			if tc.checkItems != nil {
				tc.checkItems(t, got.Items)
			}
		})
	}
}

func oracleReadInterruptedHTTP(t *testing.T, client *http.Client, rawURL string) error {
	t.Helper()
	resp, err := client.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	return err
}

func TestHTTPItemsMidReadErrorAndHTTPStatusParity(t *testing.T) {
	page1 := []byte(`{"items":[{"id":"u1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"First orchard page"}],"more_after":true}`)

	t.Run("mid_read_network_error_does_not_count_failed_page", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(page1)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("ResponseWriter does not support Hijacker")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n{\"items\":[{\"id\":\"cut\"")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-neterr", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected mid-read network error, got nil")
		}
		oracleErr := oracleReadInterruptedHTTP(t, srv.Client(), srv.URL+"/oracle-interrupted")
		if oracleErr == nil {
			t.Fatal("oracle expected mid-read network error, got nil")
		}
		if err.Error() != oracleErr.Error() {
			t.Fatalf("interrupted stream error mismatch:\n got: %q\nwant: %q", err.Error(), oracleErr.Error())
		}
		if h.Read("items") != len(page1) {
			t.Fatalf("h.Read(items) = %d, want %d (failed page must not be counted)", h.Read("items"), len(page1))
		}
		if got.Pages != 1 || len(got.Items) != 1 || got.Items[0].ID != "u1" {
			t.Fatalf("got = %+v, want 1 page with u1 before network failure", got)
		}
	})

	t.Run("http_500_counts_read_bytes_and_maps_api_error", func(t *testing.T) {
		errBody := []byte(`{"error":"upstream failed","code":"internal"}`)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(page1)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(errBody)
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-500", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected HTTP 500 error, got nil")
		}
		if err.Error() != "hub 500 internal: upstream failed" {
			t.Fatalf("err = %q, want %q", err.Error(), "hub 500 internal: upstream failed")
		}
		if h.Read("items") != len(page1)+len(errBody) {
			t.Fatalf("h.Read(items) = %d, want %d", h.Read("items"), len(page1)+len(errBody))
		}
		if got.Pages != 1 || len(got.Items) != 1 || got.Items[0].ID != "u1" {
			t.Fatalf("got = %+v, want 1 page with u1 before HTTP 500", got)
		}
	})

	t.Run("http_403_maps_to_err_no_scope_and_counts_bytes", func(t *testing.T) {
		errBody := []byte(`{"error":"missing scope","code":"permission_denied","scope":"agents.read"}`)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(errBody)
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		_, err := h.ItemsPaged(context.Background(), "m1", "s-403", ItemsQuery{Fold: true})
		if !errors.Is(err, ErrNoScope) {
			t.Fatalf("err = %v, want ErrNoScope", err)
		}
		if h.Read("items") != len(errBody) {
			t.Fatalf("h.Read(items) = %d, want %d", h.Read("items"), len(errBody))
		}
	})
}

func TestHTTPItemsBufferReuseDoesNotAliasPriorPages(t *testing.T) {
	p1UserText := "page1-start-" + strings.Repeat("A", 16<<10) + "-page1-end"
	p1InputPad := strings.Repeat("B", 16<<10)
	p2UserText := "page2-start-" + strings.Repeat("Z", 32<<10) + "-page2-end"
	p2InputPad := strings.Repeat("Y", 16<<10)
	p3UserText := "page3-start-" + strings.Repeat("Q", 16<<10) + "-page3-end"

	mustJSON := func(t *testing.T, v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	p1ToolInput := mustJSON(t, map[string]string{
		"file_path": "/orchard/page1-valve.go",
		"pad":       p1InputPad,
	})
	p2ToolInput := mustJSON(t, map[string]string{
		"file_path": "/orchard/page2-pump.go",
		"pad":       p2InputPad,
	})

	pages := [][]byte{
		mustJSON(t, map[string]any{
			"items": []map[string]any{
				{"id": "p1-u", "seq": 1, "ts": "2026-08-15T09:00:01Z", "role": "user", "kind": "text", "text": p1UserText},
				{"id": "p1-tu", "seq": 2, "ts": "2026-08-15T09:00:02Z", "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c1", "tool_input": json.RawMessage(p1ToolInput)},
				{"id": "p1-tr", "seq": 3, "ts": "2026-08-15T09:00:03Z", "role": "user", "kind": "tool_result", "tool_use_id": "c1", "text": strings.Repeat("C", 8<<10)},
			},
			"more_after": true,
			"more":       true,
		}),
		mustJSON(t, map[string]any{
			"items": []map[string]any{
				{"id": "p2-u", "seq": 4, "ts": "2026-08-15T09:00:04Z", "role": "user", "kind": "text", "text": p2UserText},
				{"id": "p2-tu", "seq": 5, "ts": "2026-08-15T09:00:05Z", "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c2", "tool_input": json.RawMessage(p2ToolInput)},
			},
			"more_after": true,
			"more":       true,
		}),
		mustJSON(t, map[string]any{
			"items": []map[string]any{
				{"id": "p3-a", "seq": 6, "ts": "2026-08-15T09:00:06Z", "role": "assistant", "kind": "text", "text": p3UserText},
			},
			"more_after": false,
			"more":       false,
		}),
	}

	for _, chunked := range []bool{false, true} {
		for _, fold := range []bool{true, false} {
			name := fmt.Sprintf("chunked=%v_fold=%v", chunked, fold)
			t.Run(name, func(t *testing.T) {
				var reqIdx atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					idx := int(reqIdx.Add(1) - 1)
					if idx >= len(pages) {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					body := pages[idx]
					w.Header().Set("Content-Type", "application/json")
					if !chunked {
						w.Header().Set("Content-Length", strconv.Itoa(len(body)))
						_, _ = w.Write(body)
						return
					}
					fl, _ := w.(http.Flusher)
					for off := 0; off < len(body); off += 2048 {
						end := min(off+2048, len(body))
						_, _ = w.Write(body[off:end])
						if fl != nil {
							fl.Flush()
						}
					}
				}))
				t.Cleanup(srv.Close)

				h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
				q := ItemsQuery{Fold: fold}
				if !fold {
					q = ItemsQuery{From: 1, Through: 6}
				}
				got, err := h.ItemsPaged(context.Background(), "m1", "s-alias", q)
				if err != nil {
					t.Fatalf("ItemsPaged: %v", err)
				}
				if got.Pages != 3 {
					t.Fatalf("got.Pages = %d, want 3", got.Pages)
				}
				if got.Items[0].Text != p1UserText {
					t.Fatalf("page 1 user Text corrupted after later page writes")
				}
				if fold {
					if len(got.Items) != 5 {
						t.Fatalf("folded len = %d, want 5", len(got.Items))
					}
					if got.Items[1].Fold == nil || !reflect.DeepEqual(got.Items[1].Fold.Files, []string{"/orchard/page1-valve.go"}) {
						t.Fatalf("page 1 fold files = %+v, want [/orchard/page1-valve.go]", got.Items[1].Fold)
					}
					if got.Items[2].Text != p2UserText {
						t.Fatalf("page 2 user Text corrupted")
					}
					if got.Items[3].Fold == nil || !reflect.DeepEqual(got.Items[3].Fold.Files, []string{"/orchard/page2-pump.go"}) {
						t.Fatalf("page 2 fold files = %+v, want [/orchard/page2-pump.go]", got.Items[3].Fold)
					}
					if got.Items[4].Text != p3UserText {
						t.Fatalf("page 3 text corrupted")
					}
				} else {
					if len(got.Items) != 6 {
						t.Fatalf("unfolded len = %d, want 6", len(got.Items))
					}
					if got.Items[1].Text != string(p1ToolInput) {
						t.Fatalf("page 1 tool_use Input string corrupted after later page writes")
					}
					if got.Items[3].Text != p2UserText {
						t.Fatalf("page 2 user Text corrupted")
					}
					if got.Items[4].Text != string(p2ToolInput) {
						t.Fatalf("page 2 tool_use Input string corrupted")
					}
					if got.Items[5].Text != p3UserText {
						t.Fatalf("page 3 text corrupted")
					}
				}
			})
		}
	}
}

func TestHTTPItemsStreamExceedingMaxResponseBytes(t *testing.T) {
	const testCap int64 = 512
	origCap := maxResponseBytes
	maxResponseBytes = testCap
	t.Cleanup(func() { maxResponseBytes = origCap })

	body := []byte(`{"items":[{"id":"u1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"` +
		strings.Repeat("orchard-overflow-", 120) + `"}],"more_after":false}`)
	if int64(len(body)) <= testCap {
		t.Fatalf("test body len = %d, must exceed %d", len(body), testCap)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
	got, err := h.ItemsPaged(context.Background(), "m1", "s-over", ItemsQuery{Fold: true})
	_, _, _, oracleBytes, oracleErr := oracleDecodeItemsPage(body, testCap)

	if err == nil || oracleErr == nil {
		t.Fatalf("expected truncation error: target=%v oracle=%v", err, oracleErr)
	}
	if err.Error() != oracleErr.Error() {
		t.Fatalf("error mismatch:\n got: %q\nwant: %q", err.Error(), oracleErr.Error())
	}
	if !strings.Contains(err.Error(), "unexpected end of JSON input") {
		t.Fatalf("err = %q, want unexpected end of JSON input", err.Error())
	}
	if h.Read("items") != int(testCap) || oracleBytes != int(testCap) {
		t.Fatalf("h.Read(items) = %d, oracleBytes = %d, want %d", h.Read("items"), oracleBytes, testCap)
	}
	if got.RawBytes != int(testCap) || got.MaxPageBytes != int(testCap) {
		t.Fatalf("got RawBytes=%d MaxPageBytes=%d, want %d / %d", got.RawBytes, got.MaxPageBytes, testCap, testCap)
	}
}

func TestReadResponseBodyDeterministicReuse(t *testing.T) {
	t.Run("reuses_capacity_and_backing_array_for_same_or_smaller_pages", func(t *testing.T) {
		sizes := []int{64 << 10, 64 << 10, 32 << 10, 64 << 10, 16 << 10}
		var buf []byte
		var firstCap int
		var firstPtr *byte

		for i, sz := range sizes {
			payload := bytes.Repeat([]byte{byte('a' + i)}, sz)
			raw, err := readResponseBody(bytes.NewReader(payload), &buf)
			if err != nil {
				t.Fatalf("page %d readResponseBody: %v", i, err)
			}
			if !bytes.Equal(raw, payload) {
				t.Fatalf("page %d payload mismatch (len=%d, want %d)", i, len(raw), len(payload))
			}
			if i == 0 {
				oracle0, oerr := io.ReadAll(bytes.NewReader(payload))
				if oerr != nil {
					t.Fatalf("oracle io.ReadAll: %v", oerr)
				}
				firstCap = cap(buf)
				firstPtr = &raw[0]
				if firstCap < sz || firstCap > cap(oracle0) {
					t.Fatalf("page 0 cap = %d, want in [%d, %d] (io.ReadAll capacity)", firstCap, sz, cap(oracle0))
				}
				continue
			}
			if cap(buf) != firstCap {
				t.Fatalf("page %d cap = %d, want unchanged %d", i, cap(buf), firstCap)
			}
			if &raw[0] != firstPtr {
				t.Fatalf("page %d backing array changed: got %p, want %p", i, &raw[0], firstPtr)
			}
		}
	})

	t.Run("grows_only_on_larger_pages_then_reuses", func(t *testing.T) {
		var buf []byte
		p0 := bytes.Repeat([]byte{'a'}, 64<<10)
		raw0, err := readResponseBody(bytes.NewReader(p0), &buf)
		if err != nil || !bytes.Equal(raw0, p0) {
			t.Fatalf("page 0 err=%v len=%d", err, len(raw0))
		}
		cap1 := cap(buf)
		ptr1 := &raw0[0]

		for idx, sz := range []int{64 << 10, 32 << 10} {
			payload := bytes.Repeat([]byte{byte('b' + idx)}, sz)
			raw, err := readResponseBody(bytes.NewReader(payload), &buf)
			if err != nil || !bytes.Equal(raw, payload) {
				t.Fatalf("same/smaller page %d err=%v len=%d", idx+1, err, len(raw))
			}
			if cap(buf) != cap1 {
				t.Fatalf("same/smaller page %d cap = %d, want unchanged %d", idx+1, cap(buf), cap1)
			}
			if &raw[0] != ptr1 {
				t.Fatalf("same/smaller page %d backing array changed: got %p, want %p", idx+1, &raw[0], ptr1)
			}
		}

		// Larger page exceeding cap1 forces growth once, then subsequent smaller pages reuse the new array.
		bigSize := cap1 + (64 << 10)
		pBig := bytes.Repeat([]byte{'x'}, bigSize)
		rawBig, err := readResponseBody(bytes.NewReader(pBig), &buf)
		if err != nil || !bytes.Equal(rawBig, pBig) {
			t.Fatalf("large page err=%v len=%d", err, len(rawBig))
		}
		capBig := cap(buf)
		ptrBig := &rawBig[0]
		if capBig <= cap1 {
			t.Fatalf("large page cap = %d, want > %d", capBig, cap1)
		}

		pAfter := bytes.Repeat([]byte{'y'}, bigSize-(16<<10))
		rawAfter, err := readResponseBody(bytes.NewReader(pAfter), &buf)
		if err != nil || !bytes.Equal(rawAfter, pAfter) {
			t.Fatalf("post-growth page err=%v len=%d", err, len(rawAfter))
		}
		if cap(buf) != capBig {
			t.Fatalf("post-growth page cap = %d, want unchanged %d", cap(buf), capBig)
		}
		if &rawAfter[0] != ptrBig {
			t.Fatalf("post-growth page backing array changed: got %p, want %p", &rawAfter[0], ptrBig)
		}
	})

	t.Run("larger_power_of_two_page_matches_readall_capacity", func(t *testing.T) {
		var buf []byte
		pSmall := bytes.Repeat([]byte{'s'}, 16<<10)
		rawSmall, err := readResponseBody(bytes.NewReader(pSmall), &buf)
		if err != nil || !bytes.Equal(rawSmall, pSmall) {
			t.Fatalf("small page err=%v len=%d", err, len(rawSmall))
		}

		pPow2 := bytes.Repeat([]byte{'p'}, 64<<10)
		oracleRaw, err := io.ReadAll(bytes.NewReader(pPow2))
		if err != nil {
			t.Fatalf("oracle io.ReadAll: %v", err)
		}
		if len(oracleRaw) != len(pPow2) {
			t.Fatalf("oracle io.ReadAll len=%d, want %d", len(oracleRaw), len(pPow2))
		}

		rawPow2, err := readResponseBody(bytes.NewReader(pPow2), &buf)
		if err != nil || !bytes.Equal(rawPow2, pPow2) {
			t.Fatalf("power-of-two growth page err=%v len=%d", err, len(rawPow2))
		}
		if cap(buf) > cap(oracleRaw) {
			t.Fatalf("cap(buf) = %d after %d-byte growth page, want <= %d (io.ReadAll capacity)",
				cap(buf), len(pPow2), cap(oracleRaw))
		}

		// Subsequent exact-capacity page must reuse the backing array without reallocating.
		ptrPow2 := &rawPow2[0]
		capPow2 := cap(buf)
		pExactCap := bytes.Repeat([]byte{'q'}, capPow2)
		rawExact, err := readResponseBody(bytes.NewReader(pExactCap), &buf)
		if err != nil || !bytes.Equal(rawExact, pExactCap) {
			t.Fatalf("exact-cap repeat page err=%v len=%d", err, len(rawExact))
		}
		if cap(buf) != capPow2 {
			t.Fatalf("exact-cap repeat page cap = %d, want unchanged %d", cap(buf), capPow2)
		}
		if &rawExact[0] != ptrPow2 {
			t.Fatalf("exact-cap repeat page backing array changed: got %p, want %p", &rawExact[0], ptrPow2)
		}

		// A page exceeding capacity by 1 byte must match bytes and io.ReadAll's capacity bound.
		pPlusOne := bytes.Repeat([]byte{'r'}, capPow2+1)
		oraclePlusOne, err := io.ReadAll(bytes.NewReader(pPlusOne))
		if err != nil {
			t.Fatalf("oracle io.ReadAll (+1): %v", err)
		}
		rawPlusOne, err := readResponseBody(bytes.NewReader(pPlusOne), &buf)
		if err != nil || !bytes.Equal(rawPlusOne, pPlusOne) {
			t.Fatalf("plus-one growth page err=%v len=%d", err, len(rawPlusOne))
		}
		if cap(buf) > cap(oraclePlusOne) {
			t.Fatalf("cap(buf) = %d after %d-byte growth page, want <= %d (io.ReadAll capacity)",
				cap(buf), len(pPlusOne), cap(oraclePlusOne))
		}
	})

	t.Run("nil_buf_matches_readall", func(t *testing.T) {
		payload := bytes.Repeat([]byte{'n'}, 64<<10)
		oracleRaw, err := io.ReadAll(bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("oracle io.ReadAll: %v", err)
		}
		raw, err := readResponseBody(bytes.NewReader(payload), nil)
		if err != nil || !bytes.Equal(raw, payload) {
			t.Fatalf("nil buf readResponseBody err=%v len=%d", err, len(raw))
		}
		if cap(raw) != cap(oracleRaw) {
			t.Fatalf("nil buf cap = %d, want %d (io.ReadAll capacity)", cap(raw), cap(oracleRaw))
		}
	})

	t.Run("empty_body_matches_readall_and_preserves_buffer", func(t *testing.T) {
		oracleEmpty, oerr := io.ReadAll(bytes.NewReader(nil))
		if oerr != nil {
			t.Fatalf("oracle io.ReadAll empty: %v", oerr)
		}

		// nil buffer with empty body
		rawNil, err := readResponseBody(bytes.NewReader(nil), nil)
		if err != nil || len(rawNil) != len(oracleEmpty) {
			t.Fatalf("nil buf empty err=%v len=%d, want nil / %d", err, len(rawNil), len(oracleEmpty))
		}

		// fresh zero-cap buffer with empty body
		var freshBuf []byte
		rawFresh, err := readResponseBody(bytes.NewReader(nil), &freshBuf)
		if err != nil || len(rawFresh) != len(oracleEmpty) || cap(freshBuf) > cap(oracleEmpty) {
			t.Fatalf("fresh buf empty err=%v len=%d cap=%d, want nil / %d / <= %d",
				err, len(rawFresh), cap(freshBuf), len(oracleEmpty), cap(oracleEmpty))
		}

		// pre-warmed buffer with empty body retains capacity and backing array for the next page
		var buf []byte
		pInit := bytes.Repeat([]byte{'e'}, 16<<10)
		rawInit, err := readResponseBody(bytes.NewReader(pInit), &buf)
		if err != nil || !bytes.Equal(rawInit, pInit) {
			t.Fatalf("init page err=%v len=%d", err, len(rawInit))
		}
		capInit := cap(buf)
		ptrInit := &rawInit[0]

		rawEmpty, err := readResponseBody(bytes.NewReader(nil), &buf)
		if err != nil || len(rawEmpty) != len(oracleEmpty) {
			t.Fatalf("warm buf empty err=%v len=%d, want nil / %d", err, len(rawEmpty), len(oracleEmpty))
		}
		if cap(buf) != capInit {
			t.Fatalf("warm buf empty cap = %d, want unchanged %d", cap(buf), capInit)
		}

		pNext := bytes.Repeat([]byte{'f'}, 8<<10)
		rawNext, err := readResponseBody(bytes.NewReader(pNext), &buf)
		if err != nil || !bytes.Equal(rawNext, pNext) {
			t.Fatalf("post-empty page err=%v len=%d", err, len(rawNext))
		}
		if cap(buf) != capInit || &rawNext[0] != ptrInit {
			t.Fatalf("post-empty page cap=%d ptr=%p, want cap=%d ptr=%p", cap(buf), &rawNext[0], capInit, ptrInit)
		}
	})

	t.Run("probe_handles_empty_reads_and_single_byte_eof", func(t *testing.T) {
		buf := make([]byte, 0, 8)
		ptr0 := &buf[:1][0]

		// Exact capacity with a (0, nil) read before (0, io.EOF) reuses the slice and matches io.ReadAll.
		exactSteps := []readStep{
			{data: []byte("abcdefgh"), err: nil},
			{data: nil, err: nil},
			{data: nil, err: io.EOF},
		}
		oracleExact, oerr := io.ReadAll(&scriptedReader{steps: exactSteps})
		if oerr != nil {
			t.Fatalf("oracle exact read: %v", oerr)
		}
		rawExact, err := readResponseBody(&scriptedReader{steps: exactSteps}, &buf)
		if err != nil || !bytes.Equal(rawExact, oracleExact) {
			t.Fatalf("exact scripted read err=%v got=%q want=%q", err, string(rawExact), string(oracleExact))
		}
		if cap(buf) != 8 || &rawExact[0] != ptr0 {
			t.Fatalf("exact scripted read cap=%d ptr=%p, want cap=8 ptr=%p", cap(buf), &rawExact[0], ptr0)
		}

		// Capacity + 1 where the probe byte arrives together with io.EOF matches io.ReadAll.
		plusOneSteps := []readStep{
			{data: []byte("12345678"), err: nil},
			{data: nil, err: nil},
			{data: []byte("9"), err: io.EOF},
		}
		oraclePlusOne, oerr := io.ReadAll(&scriptedReader{steps: plusOneSteps})
		if oerr != nil {
			t.Fatalf("oracle plus-one EOF read: %v", oerr)
		}
		rawPlusOne, err := readResponseBody(&scriptedReader{steps: plusOneSteps}, &buf)
		if err != nil || !bytes.Equal(rawPlusOne, oraclePlusOne) {
			t.Fatalf("plus-one EOF scripted read err=%v got=%q want=%q", err, string(rawPlusOne), string(oraclePlusOne))
		}
	})

	t.Run("mid_stream_disconnect_matches_readall_at_all_boundaries", func(t *testing.T) {
		cases := []struct {
			name        string
			steps       []readStep
			expectClear bool
		}{
			{
				name: "before_cap",
				steps: []readStep{
					{data: []byte("abcd"), err: nil},
					{data: nil, err: io.ErrUnexpectedEOF},
				},
			},
			{
				name: "at_exact_cap_zero_byte_err",
				steps: []readStep{
					{data: []byte("abcdefgh"), err: nil},
					{data: nil, err: io.ErrUnexpectedEOF},
				},
			},
			{
				name: "at_exact_cap_one_byte_with_err",
				steps: []readStep{
					{data: []byte("abcdefgh"), err: nil},
					{data: []byte("9"), err: io.ErrUnexpectedEOF},
				},
			},
			{
				name: "after_cap_overflow",
				steps: []readStep{
					{data: []byte("abcdefgh"), err: nil},
					{data: []byte("9"), err: nil},
					{data: []byte("xyz"), err: io.ErrUnexpectedEOF},
				},
				expectClear: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, oracleErr := io.ReadAll(&scriptedReader{steps: tc.steps})
				if oracleErr == nil {
					t.Fatal("oracle expected disconnect error, got nil")
				}
				buf := make([]byte, 0, 8)
				_, err := readResponseBody(&scriptedReader{steps: tc.steps}, &buf)
				if err == nil {
					t.Fatal("readResponseBody expected disconnect error, got nil")
				}
				if err.Error() != oracleErr.Error() || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("error mismatch: got %q, want %q", err.Error(), oracleErr.Error())
				}
				if tc.expectClear && (buf != nil || cap(buf) != 0) {
					t.Fatalf("overflow error left buf cap=%d (nil=%v), want nil / 0", cap(buf), buf == nil)
				}
			})
		}
	})

	t.Run("oversized_page_drops_buffer_and_next_small_page_matches_readall", func(t *testing.T) {
		const (
			capLimit  = 4 << 20
			smallSize = 16 << 10
		)
		pSmall := bytes.Repeat([]byte{'s'}, smallSize)
		oracleSmall, err := io.ReadAll(bytes.NewReader(pSmall))
		if err != nil {
			t.Fatalf("oracle io.ReadAll small: %v", err)
		}

		// Oversized first page is not retained; next small page matches io.ReadAll.
		var buf []byte
		pOver := bytes.Repeat([]byte{'o'}, capLimit+1024)
		rawOver, err := readResponseBody(bytes.NewReader(pOver), &buf)
		if err != nil || !bytes.Equal(rawOver, pOver) {
			t.Fatalf("oversized first page err=%v len=%d", err, len(rawOver))
		}
		if buf != nil || cap(buf) != 0 {
			t.Fatalf("oversized first page retained buf cap=%d (nil=%v), want nil / 0", cap(buf), buf == nil)
		}

		rawSmall, err := readResponseBody(bytes.NewReader(pSmall), &buf)
		if err != nil || !bytes.Equal(rawSmall, pSmall) {
			t.Fatalf("small page after oversized err=%v len=%d", err, len(rawSmall))
		}
		if cap(buf) != cap(oracleSmall) {
			t.Fatalf("small page after oversized cap = %d, want %d (io.ReadAll capacity)", cap(buf), cap(oracleSmall))
		}
		ptrSmall := &rawSmall[0]

		// Subsequent page within cap resumes normal backing-array reuse.
		pTiny := bytes.Repeat([]byte{'t'}, 8<<10)
		rawTiny, err := readResponseBody(bytes.NewReader(pTiny), &buf)
		if err != nil || !bytes.Equal(rawTiny, pTiny) {
			t.Fatalf("tiny page after small err=%v len=%d", err, len(rawTiny))
		}
		if cap(buf) != cap(oracleSmall) || &rawTiny[0] != ptrSmall {
			t.Fatalf("tiny page cap=%d ptr=%p, want cap=%d ptr=%p", cap(buf), &rawTiny[0], cap(oracleSmall), ptrSmall)
		}

		// Exact capLimit page reuses the slice, while capLimit+1 drops the buffer.
		exactBuf := make([]byte, 0, capLimit)
		ptrExact := &exactBuf[:1][0]
		pExact := bytes.Repeat([]byte{'e'}, capLimit)
		rawExact, err := readResponseBody(bytes.NewReader(pExact), &exactBuf)
		if err != nil || !bytes.Equal(rawExact, pExact) {
			t.Fatalf("exact-limit page err=%v len=%d", err, len(rawExact))
		}
		if cap(exactBuf) != capLimit || &rawExact[0] != ptrExact {
			t.Fatalf("exact-limit page cap=%d ptr=%p, want cap=%d ptr=%p", cap(exactBuf), &rawExact[0], capLimit, ptrExact)
		}

		pOverByOne := bytes.Repeat([]byte{'x'}, capLimit+1)
		rawOverByOne, err := readResponseBody(bytes.NewReader(pOverByOne), &exactBuf)
		if err != nil || !bytes.Equal(rawOverByOne, pOverByOne) {
			t.Fatalf("over-by-one page err=%v len=%d", err, len(rawOverByOne))
		}
		if exactBuf != nil || cap(exactBuf) != 0 {
			t.Fatalf("over-by-one page retained buf cap=%d (nil=%v), want nil / 0", cap(exactBuf), exactBuf == nil)
		}

		rawSmallAfterExact, err := readResponseBody(bytes.NewReader(pSmall), &exactBuf)
		if err != nil || !bytes.Equal(rawSmallAfterExact, pSmall) {
			t.Fatalf("small page after over-by-one err=%v len=%d", err, len(rawSmallAfterExact))
		}
		if cap(exactBuf) != cap(oracleSmall) {
			t.Fatalf("small page after over-by-one cap = %d, want %d (io.ReadAll capacity)", cap(exactBuf), cap(oracleSmall))
		}
	})

	t.Run("readall_path_retains_within_cap_limit", func(t *testing.T) {
		backing := bytes.Repeat([]byte{'m'}, maxReusableResponseBytes+1)
		probeCap := func(n int) int {
			raw, err := io.ReadAll(bytes.NewReader(backing[:n]))
			if err != nil {
				t.Fatalf("oracle io.ReadAll(%d): %v", n, err)
			}
			return cap(raw)
		}

		// Probe maxReusableResponseBytes (and -1) first so runtimes whose io.ReadAll
		// produces an exact cap == maxReusableResponseBytes exercise the exact boundary;
		// otherwise narrow dynamically to the largest payload whose io.ReadAll capacity
		// stays within maxReusableResponseBytes.
		bestLen, bestCap := 0, 0
		for _, candidate := range []int{maxReusableResponseBytes, maxReusableResponseBytes - 1} {
			if c := probeCap(candidate); c <= maxReusableResponseBytes {
				bestLen, bestCap = candidate, c
				break
			}
		}
		if bestLen == 0 {
			lo, hi := 1, maxReusableResponseBytes-1
			for hi-lo > 16<<10 {
				mid := lo + (hi-lo)/2
				if c := probeCap(mid); c <= maxReusableResponseBytes {
					lo, bestLen, bestCap = mid, mid, c
				} else {
					hi = mid
				}
			}
		}
		if bestLen == 0 || bestCap == 0 || bestCap > maxReusableResponseBytes {
			t.Fatalf("failed to find io.ReadAll size within limit %d: len=%d cap=%d",
				maxReusableResponseBytes, bestLen, bestCap)
		}

		// Fresh nil buffer takes the io.ReadAll path in readResponseBody.
		var buf []byte
		raw, err := readResponseBody(bytes.NewReader(backing[:bestLen]), &buf)
		if err != nil || !bytes.Equal(raw, backing[:bestLen]) {
			t.Fatalf("readResponseBody(%d) err=%v len=%d", bestLen, err, len(raw))
		}
		if buf == nil || cap(buf) != bestCap {
			t.Fatalf("readResponseBody(%d) retained buf cap=%d (nil=%v), want %d (<= %d)",
				bestLen, cap(buf), buf == nil, bestCap, maxReusableResponseBytes)
		}

		// Subsequent small page reuses the retained backing array.
		ptr := &raw[0]
		pSmall := bytes.Repeat([]byte{'k'}, 16<<10)
		rawSmall, err := readResponseBody(bytes.NewReader(pSmall), &buf)
		if err != nil || !bytes.Equal(rawSmall, pSmall) {
			t.Fatalf("small follow-up page err=%v len=%d", err, len(rawSmall))
		}
		if cap(buf) != bestCap || &rawSmall[0] != ptr {
			t.Fatalf("small follow-up cap=%d ptr=%p, want cap=%d ptr=%p", cap(buf), &rawSmall[0], bestCap, ptr)
		}

		// Overflowing a smaller buffer through io.ReadAll within cap still retains the slice.
		var bufGrow []byte
		pInit := bytes.Repeat([]byte{'i'}, 8<<10)
		if _, err := readResponseBody(bytes.NewReader(pInit), &bufGrow); err != nil {
			t.Fatalf("init page err=%v", err)
		}
		rawGrow, err := readResponseBody(bytes.NewReader(backing[:bestLen]), &bufGrow)
		if err != nil || !bytes.Equal(rawGrow, backing[:bestLen]) {
			t.Fatalf("overflow readResponseBody(%d) err=%v len=%d", bestLen, err, len(rawGrow))
		}
		if bufGrow == nil || cap(bufGrow) != bestCap {
			t.Fatalf("overflow readResponseBody(%d) retained buf cap=%d (nil=%v), want %d",
				bestLen, cap(bufGrow), bufGrow == nil, bestCap)
		}
	})
}

type readStep struct {
	data []byte
	err  error
}

type scriptedReader struct {
	steps []readStep
	idx   int
}

func (s *scriptedReader) Read(p []byte) (int, error) {
	if s.idx >= len(s.steps) {
		return 0, io.EOF
	}
	st := s.steps[s.idx]
	s.idx++
	n := copy(p, st.data)
	return n, st.err
}

func TestHTTPItemsPageRawByteMetrics(t *testing.T) {
	p1 := []byte(`{"items":[{"id":"u1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"short page"}],"more_after":true}`)
	p2 := []byte(`{"items":[{"id":"u2","seq":2,"ts":"2026-08-15T09:00:02Z","role":"user","kind":"text","text":"` + strings.Repeat("orchard-", 40) + `"}],"more_after":true}`)
	p3 := []byte(`{"items":[{"id":"a3","seq":3,"ts":"2026-08-15T09:00:03Z","role":"assistant","kind":"text","text":"end"}],"more_after":false}`)

	t.Run("multi_page_success", func(t *testing.T) {
		pages := [][]byte{p1, p2, p3}
		var idx atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			i := int(idx.Add(1) - 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(pages[i])
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-ok", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("ItemsPaged: %v", err)
		}
		wantTotal := len(p1) + len(p2) + len(p3)
		wantMax := len(p2)
		if got.RawBytes != wantTotal || got.MaxPageBytes != wantMax || h.Read("items") != wantTotal {
			t.Fatalf("got RawBytes=%d MaxPageBytes=%d h.Read=%d, want %d / %d / %d",
				got.RawBytes, got.MaxPageBytes, h.Read("items"), wantTotal, wantMax, wantTotal)
		}
	})

	t.Run("bad_json_on_second_page_still_counts_full_read_bytes", func(t *testing.T) {
		badPage := []byte(`{"items":[{"id":"broken","seq":2` + strings.Repeat(" ", 400))
		var idx atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if idx.Add(1) == 1 {
				_, _ = w.Write(p1)
				return
			}
			_, _ = w.Write(badPage)
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-badjson", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected JSON syntax error on page 2")
		}
		wantTotal := len(p1) + len(badPage)
		wantMax := max(len(p1), len(badPage))
		if got.RawBytes != wantTotal || got.MaxPageBytes != wantMax || h.Read("items") != wantTotal {
			t.Fatalf("got RawBytes=%d MaxPageBytes=%d h.Read=%d, want %d / %d / %d",
				got.RawBytes, got.MaxPageBytes, h.Read("items"), wantTotal, wantMax, wantTotal)
		}
	})

	t.Run("http_500_on_second_page_counts_full_read_bytes", func(t *testing.T) {
		errBody := []byte(`{"error":"upstream failed","code":"internal"}`)
		var idx atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if idx.Add(1) == 1 {
				_, _ = w.Write(p1)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(errBody)
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-err500", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected HTTP 500 error on page 2")
		}
		wantTotal := len(p1) + len(errBody)
		wantMax := max(len(p1), len(errBody))
		if got.RawBytes != wantTotal || got.MaxPageBytes != wantMax || h.Read("items") != wantTotal {
			t.Fatalf("got RawBytes=%d MaxPageBytes=%d h.Read=%d, want %d / %d / %d",
				got.RawBytes, got.MaxPageBytes, h.Read("items"), wantTotal, wantMax, wantTotal)
		}
	})

	t.Run("mid_read_network_error_counts_only_completed_pages", func(t *testing.T) {
		var idx atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if idx.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(p1)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("ResponseWriter does not support Hijacker")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n{\"items\":[")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)

		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-netfail", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected mid-read network error on page 2")
		}
		oracleErr := oracleReadInterruptedHTTP(t, srv.Client(), srv.URL+"/oracle-interrupted")
		if oracleErr == nil {
			t.Fatal("oracle expected mid-read network error, got nil")
		}
		if err.Error() != oracleErr.Error() {
			t.Fatalf("interrupted stream error mismatch:\n got: %q\nwant: %q", err.Error(), oracleErr.Error())
		}
		if got.RawBytes != len(p1) || got.MaxPageBytes != len(p1) || h.Read("items") != len(p1) {
			t.Fatalf("got RawBytes=%d MaxPageBytes=%d h.Read=%d, want %d / %d / %d",
				got.RawBytes, got.MaxPageBytes, h.Read("items"), len(p1), len(p1), len(p1))
		}
	})
}

func TestHTTPDoBufDeclaredContentLengthExceedingActualStream(t *testing.T) {
	const declaredLen = 16 << 20
	partial := bytes.Repeat([]byte{'x'}, 4096)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("ResponseWriter does not support Hijacker")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", declaredLen)
		_, _ = rw.Write(partial)
		_ = rw.Flush()
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)

	h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
	var buf []byte
	var out struct {
		Items []hubItem `json:"items"`
	}
	n, err := h.doBuf(context.Background(), "items", http.MethodGet, "/api/v1/sessions/m1/s-inflated/items", nil, nil, &out, &buf)
	if err == nil {
		t.Fatal("expected mid-stream disconnect error, got nil")
	}
	oracleErr := oracleReadInterruptedHTTP(t, srv.Client(), srv.URL+"/api/v1/sessions/m1/s-inflated/items")
	if oracleErr == nil {
		t.Fatal("oracle expected mid-stream disconnect error, got nil")
	}
	if err.Error() != oracleErr.Error() {
		t.Fatalf("error text mismatch:\n got: %q\nwant: %q", err.Error(), oracleErr.Error())
	}
	if n != 0 || h.Read("items") != 0 {
		t.Fatalf("failed read counted bytes: n=%d h.Read=%d, want 0 / 0", n, h.Read("items"))
	}
	if buf != nil || cap(buf) != 0 {
		t.Fatalf("buf cap = %d (nil=%v) after failed first page, want nil / 0 (declared Content-Length %d)",
			cap(buf), buf == nil, declaredLen)
	}
}
