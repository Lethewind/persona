package feishubot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const codeIPWhitelist = 99991401

type finalTokenStubError struct{ msg string }

func (e finalTokenStubError) Error() string    { return e.msg }
func (e finalTokenStubError) FinalToken() bool { return true }

type stubTokenSource struct {
	calls atomic.Int32
	fn    func(attempt int32) (string, time.Duration, error)
}

func (s *stubTokenSource) TenantToken(context.Context) (string, time.Duration, error) {
	return s.fn(s.calls.Add(1))
}

func (s *stubTokenSource) Endpoint(context.Context) (string, time.Duration, error) {
	return "", 0, errors.New("unused")
}

func TestCallRetries230429Policy(t *testing.T) {
	ctx := context.Background()

	t.Run("idempotent GET retries 400 and 200 with 230429 and honors reset", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
			t.Run("http_"+strconv.Itoa(status), func(t *testing.T) {
				c, _, hits, tokens := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, n *atomic.Int32) {
					if n.Load() == 1 {
						w.Header().Set("X-Ogw-Ratelimit-Reset", "3")
						w.WriteHeader(status)
						okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
						return
					}
					botInfoOK(w)
				})
				slept := recordSleeps()
				info, err := c.BotInfo(ctx)
				if err != nil || info.OpenID != "o1" || hits.Load() != 2 || tokens.Load() != 1 {
					t.Fatalf("info=%+v err=%v hits=%d tokens=%d", info, err, hits.Load(), tokens.Load())
				}
				if len(*slept) != 1 || (*slept)[0] != 3*time.Second {
					t.Fatalf("sleeps=%v, want [3s]", *slept)
				}
			})
		}
	})

	t.Run("keyed POST retries 400 and 200 with 230429 preserving uuid", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
			for _, op := range []string{"send", "reply"} {
				t.Run(fmt.Sprintf("%s/http_%d", op, status), func(t *testing.T) {
					const wantUUID = "stable-uuid-230429"
					var seenUUIDs []string
					c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, n *atomic.Int32) {
						var in map[string]any
						body, _ := io.ReadAll(r.Body)
						_ = json.Unmarshal(body, &in)
						if u, ok := in["uuid"].(string); ok {
							seenUUIDs = append(seenUUIDs, u)
						}
						if n.Load() == 1 {
							w.Header().Set("X-Ogw-Ratelimit-Reset", "2")
							w.WriteHeader(status)
							okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
							return
						}
						okJSON(w, map[string]any{"code": 0, "data": map[string]any{"message_id": "om_ok"}})
					})
					slept := recordSleeps()
					var id string
					var err error
					if op == "send" {
						id, err = c.Send(ctx, "chat_id", "oc_synthetic", TypeText, TextContent("hi"), wantUUID)
					} else {
						id, err = c.Reply(ctx, "om_parent", TypeText, TextContent("hi"), wantUUID, false)
					}
					if err != nil || id != "om_ok" || hits.Load() != 2 {
						t.Fatalf("id=%q err=%v hits=%d", id, err, hits.Load())
					}
					if len(*slept) != 1 || (*slept)[0] != 2*time.Second {
						t.Fatalf("sleeps=%v, want [2s]", *slept)
					}
					if len(seenUUIDs) != 2 || seenUUIDs[0] != wantUUID || seenUUIDs[1] != wantUUID {
						t.Fatalf("seenUUIDs=%v, want two copies of %q", seenUUIDs, wantUUID)
					}
				})
			}
		}
	})

	t.Run("unkeyed POST never retries 230429", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
			for _, op := range []string{"send", "reply"} {
				t.Run(fmt.Sprintf("%s/http_%d", op, status), func(t *testing.T) {
					c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) {
						w.Header().Set("X-Ogw-Ratelimit-Reset", "2")
						w.WriteHeader(status)
						okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
					})
					slept := recordSleeps()
					var err error
					if op == "send" {
						_, err = c.Send(ctx, "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "")
					} else {
						_, err = c.Reply(ctx, "om_parent", TypeText, TextContent("hi"), "", false)
					}
					var apiErr *APIError
					if !errors.As(err, &apiErr) || apiErr.Code != codeOpRateLimited || hits.Load() != 1 || len(*slept) != 0 {
						t.Fatalf("err=%v hits=%d sleeps=%v, want 230429 with 1 hit and 0 sleeps", err, hits.Load(), *slept)
					}
				})
			}
		}
	})

	t.Run("PATCH and PUT updatesMessage keep short backoff only on 230429", func(t *testing.T) {
		ops := map[string]func(*Client) error{
			"patch_update_card": func(c *Client) error { return c.UpdateCard(ctx, "om_synthetic", `{"elements":[]}`) },
			"put_cot_append": func(c *Client) error {
				return c.CotAppend(ctx, "cot_synthetic", "om_synthetic", CotParagraph("p1", "working"))
			},
		}
		for opName, do := range ops {
			for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
				t.Run(fmt.Sprintf("%s/http_%d", opName, status), func(t *testing.T) {
					c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, n *atomic.Int32) {
						if n.Load() == 1 {
							w.Header().Set("X-Ogw-Ratelimit-Reset", "12")
							w.Header().Set("Retry-After", "15")
							w.WriteHeader(status)
							okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
							return
						}
						okJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
					})
					slept := recordSleeps()
					if err := do(c); err != nil {
						t.Fatalf("err=%v, want success after short backoff", err)
					}
					if hits.Load() != 2 || len(*slept) != 1 || (*slept)[0] > callBackoff[0]*5/4 {
						t.Fatalf("hits=%d sleeps=%v, want 2 hits and 1 short backoff <= %v",
							hits.Load(), *slept, callBackoff[0]*5/4)
					}
				})
			}
		}
	})

	t.Run("230429 reset past callMaxRetryWait gives up immediately", func(t *testing.T) {
		c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) {
			w.Header().Set("X-Ogw-Ratelimit-Reset", strconv.Itoa(int(callMaxRetryWait/time.Second)+5))
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
		})
		slept := recordSleeps()
		err := callOnce(c)
		if !RateLimited(err) || errorCode(err) != codeOpRateLimited || hits.Load() != 1 || len(*slept) != 0 {
			t.Fatalf("err=%v hits=%d sleeps=%v, want immediate 230429 failure", err, hits.Load(), *slept)
		}
	})

	t.Run("99991401 IP whitelist rejection is never retried", func(t *testing.T) {
		ops := map[string]func(*Client) error{
			"get": callOnce,
			"keyed_post": func(c *Client) error {
				_, err := c.Send(ctx, "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "u1")
				return err
			},
			"patch":    func(c *Client) error { return c.UpdateCard(ctx, "om_synthetic", `{"elements":[]}`) },
			"resource": func(c *Client) error { _, _, err := downloadOnce(ctx, c); return err },
		}
		for opName, do := range ops {
			for _, status := range []int{http.StatusBadRequest, http.StatusOK} {
				if opName == "resource" && status == http.StatusOK {
					continue // HTTP 200 on Resource is always the downloaded file body.
				}
				t.Run(fmt.Sprintf("%s/http_%d", opName, status), func(t *testing.T) {
					c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) {
						w.Header().Set("X-Ogw-Ratelimit-Reset", "2")
						w.WriteHeader(status)
						okJSON(w, map[string]any{"code": codeIPWhitelist, "msg": "ip not in whitelist"})
					})
					slept := recordSleeps()
					err := do(c)
					var apiErr *APIError
					if !errors.As(err, &apiErr) || apiErr.Code != codeIPWhitelist || hits.Load() != 1 || len(*slept) != 0 {
						t.Fatalf("err=%v hits=%d sleeps=%v, want 99991401 with 1 hit and 0 sleeps", err, hits.Load(), *slept)
					}
				})
			}
		}
	})
}

func TestResourceRetries230429(t *testing.T) {
	ctx := context.Background()

	t.Run("retries HTTP 400 and 429 with 230429 and honors reset", func(t *testing.T) {
		for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests} {
			t.Run("http_"+strconv.Itoa(status), func(t *testing.T) {
				c, _, hits, tokens := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, n *atomic.Int32) {
					if n.Load() == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("X-Ogw-Ratelimit-Reset", "3")
						w.WriteHeader(status)
						okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
						return
					}
					w.Header().Set("Content-Type", "image/png")
					_, _ = io.WriteString(w, "png-bytes")
				})
				slept := recordSleeps()
				b, ct, err := downloadOnce(ctx, c)
				if err != nil || string(b) != "png-bytes" || ct != "image/png" || hits.Load() != 2 || tokens.Load() != 1 {
					t.Fatalf("b=%q ct=%q err=%v hits=%d tokens=%d", b, ct, err, hits.Load(), tokens.Load())
				}
				if len(*slept) != 1 || (*slept)[0] != 3*time.Second {
					t.Fatalf("sleeps=%v, want [3s]", *slept)
				}
			})
		}
	})

	t.Run("exhausts callMaxAttempts on persistent HTTP 400 230429", func(t *testing.T) {
		c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Ogw-Ratelimit-Reset", "1")
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
		})
		slept := recordSleeps()
		b, _, err := downloadOnce(ctx, c)
		var apiErr *APIError
		if b != nil || !errors.As(err, &apiErr) || apiErr.Code != codeOpRateLimited ||
			hits.Load() != callMaxAttempts || len(*slept) != callMaxAttempts-1 {
			t.Fatalf("b=%q err=%v hits=%d sleeps=%v", b, err, hits.Load(), *slept)
		}
	})

	t.Run("HTTP 200 JSON file containing 230429 stays file bytes", func(t *testing.T) {
		const rawBody = `{"code":230429,"msg":"saved json payload"}`
		c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, _ *http.Request, _ *atomic.Int32) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, rawBody)
		})
		slept := recordSleeps()
		b, ct, err := c.Resource(ctx, "om_synthetic", "file_synthetic", "file", 1024)
		if err != nil || string(b) != rawBody || ct != "application/json" || hits.Load() != 1 || len(*slept) != 0 {
			t.Fatalf("b=%q ct=%q err=%v hits=%d sleeps=%v", b, ct, err, hits.Load(), *slept)
		}
	})
}

func TestResourceTokenErrorPolicy(t *testing.T) {
	ctx := context.Background()

	t.Run("recovers from transient token errors within callMaxAttempts", func(t *testing.T) {
		cases := []struct {
			name string
			fail func(w http.ResponseWriter)
		}{
			{"http_502", func(w http.ResponseWriter) { http.Error(w, "bad gateway", http.StatusBadGateway) }},
			{"http_429_non_json", func(w http.ResponseWriter) { http.Error(w, "too many requests", http.StatusTooManyRequests) }},
			{"feishu_99991400", func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusTooManyRequests)
				okJSON(w, map[string]any{"code": codeRateLimited, "msg": "frequency limit"})
			}},
			{"feishu_230429", func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				okJSON(w, map[string]any{"code": codeOpRateLimited, "msg": "operation frequency limit"})
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var tokenHits, apiHits, sleeps atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
						if tokenHits.Add(1) < 2 {
							tc.fail(w)
							return
						}
						okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok_recovered", "expire": 7200})
						return
					}
					apiHits.Add(1)
					w.Header().Set("Content-Type", "image/png")
					_, _ = io.WriteString(w, "img-ok")
				}))
				defer srv.Close()

				prev := callSleep
				callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
				defer func() { callSleep = prev }()

				c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
				b, ct, err := downloadOnce(ctx, c)
				if err != nil || string(b) != "img-ok" || ct != "image/png" ||
					tokenHits.Load() != 2 || apiHits.Load() != 1 || sleeps.Load() != 1 {
					t.Fatalf("b=%q ct=%q err=%v tokenHits=%d apiHits=%d sleeps=%d",
						b, ct, err, tokenHits.Load(), apiHits.Load(), sleeps.Load())
				}
			})
		}
	})

	t.Run("forced refresh after tokenGone retries transient fetch and preserves forcedFresh", func(t *testing.T) {
		var tokenHits, apiHits, sleeps atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
				switch tokenHits.Add(1) {
				case 1:
					okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok_old", "expire": 7200})
				case 2:
					http.Error(w, "bad gateway", http.StatusBadGateway)
				default:
					okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok_new", "expire": 7200})
				}
				return
			}
			apiHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok_new" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				okJSON(w, map[string]any{"code": 99991663, "msg": "token expired"})
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "file-ok")
		}))
		defer srv.Close()

		prev := callSleep
		callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
		defer func() { callSleep = prev }()

		c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
		b, _, err := downloadOnce(ctx, c)
		if err != nil || string(b) != "file-ok" || tokenHits.Load() != 3 || apiHits.Load() != 2 || sleeps.Load() != 1 {
			t.Fatalf("b=%q err=%v tokenHits=%d apiHits=%d sleeps=%d",
				b, err, tokenHits.Load(), apiHits.Load(), sleeps.Load())
		}
	})

	t.Run("context cancel during token retry backoff returns ctx.Err", func(t *testing.T) {
		var tokenHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenHits.Add(1)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}))
		defer srv.Close()

		runCtx, cancel := context.WithCancel(ctx)
		prev := callSleep
		callSleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
		defer func() { callSleep = prev }()

		c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
		_, _, err := downloadOnce(runCtx, c)
		if !errors.Is(err, context.Canceled) || tokenHits.Load() != 1 {
			t.Fatalf("err=%v tokenHits=%d, want context.Canceled with 1 hit", err, tokenHits.Load())
		}
	})

	t.Run("permanent auth codes fail fast in 1 attempt with 0 sleeps and no quota pause", func(t *testing.T) {
		for _, code := range []int{10003, 10014, 20001, 99991660, 99991665} {
			t.Run("code_"+strconv.Itoa(code), func(t *testing.T) {
				var tokenHits, apiHits, sleeps atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
						tokenHits.Add(1)
						w.WriteHeader(http.StatusBadRequest)
						okJSON(w, map[string]any{"code": code, "msg": "synthetic permanent credential failure"})
						return
					}
					apiHits.Add(1)
				}))
				defer srv.Close()

				prev := callSleep
				callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
				defer func() { callSleep = prev }()

				c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
				_, _, err := downloadOnce(ctx, c)
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Code != code || apiErr.Op != "token" {
					t.Fatalf("err=%v, want *APIError{Op: token, Code: %d}", err, code)
				}
				if tokenHits.Load() != 1 || apiHits.Load() != 0 || sleeps.Load() != 0 {
					t.Fatalf("tokenHits=%d apiHits=%d sleeps=%d, want 1/0/0", tokenHits.Load(), apiHits.Load(), sleeps.Load())
				}
				if _, allowErr := c.quota().Allow(); allowErr != nil {
					t.Fatalf("permanent auth code %d unexpectedly tripped quota pause: %v", code, allowErr)
				}
			})
		}
	})

	t.Run("finalTokenError fails fast in 1 attempt with 0 sleeps", func(t *testing.T) {
		var sleeps atomic.Int32
		prev := callSleep
		callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
		defer func() { callSleep = prev }()

		boom := finalTokenStubError{msg: "token provider disabled"}
		src := &stubTokenSource{fn: func(int32) (string, time.Duration, error) { return "", 0, boom }}
		c := NewWithTokens("cli_synthetic", src, "https://open.example.invalid")
		_, _, err := downloadOnce(ctx, c)
		if !errors.Is(err, boom) || src.calls.Load() != 1 || sleeps.Load() != 0 {
			t.Fatalf("err=%v calls=%d sleeps=%d, want final error with 1 call and 0 sleeps", err, src.calls.Load(), sleeps.Load())
		}
	})

	t.Run("monthly quota 99991403 records quota pause and fails fast", func(t *testing.T) {
		var tokenHits, apiHits, sleeps atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
				tokenHits.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				okJSON(w, map[string]any{"code": 99991403, "msg": "monthly api call quota exceeded"})
				return
			}
			apiHits.Add(1)
		}))
		defer srv.Close()

		prev := callSleep
		callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
		defer func() { callSleep = prev }()

		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		c := New("cli_synthetic", "secret_synthetic", srv.URL).
			WithHTTP(srv.Client()).
			WithNow(func() time.Time { return now }).
			WithLogf(func(string, ...any) {})

		_, _, err := downloadOnce(ctx, c)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != 99991403 || tokenHits.Load() != 1 || apiHits.Load() != 0 || sleeps.Load() != 0 {
			t.Fatalf("first call err=%v tokenHits=%d apiHits=%d sleeps=%d", err, tokenHits.Load(), apiHits.Load(), sleeps.Load())
		}
		_, _, err = downloadOnce(ctx, c)
		var paused *QuotaPausedError
		if !errors.As(err, &paused) || paused.Code() != 99991403 || !paused.ResumeAt().Equal(now.Add(time.Hour)) || tokenHits.Load() != 1 {
			t.Fatalf("second call err=%v tokenHits=%d, want QuotaPausedError with 0 extra hits", err, tokenHits.Load())
		}
	})
}

func TestRapidResourceTokenRetryPolicy(t *testing.T) {
	permanentCodes := []int{10003, 10014, 20001, 99991660, 99991665}
	permanentStatuses := []int{http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	transientKinds := []string{"http_500", "http_502", "http_503", "http_429", "code_99991400", "code_230429", "net_err"}

	prev := callSleep
	t.Cleanup(func() { callSleep = prev })

	rapid.Check(t, func(rt *rapid.T) {
		var tokenHits, apiHits, sleeps atomic.Int32
		callSleep = func(context.Context, time.Duration) error {
			sleeps.Add(1)
			return nil
		}

		isPermanent := rapid.Bool().Draw(rt, "isPermanent")
		var permCode, permStatus int
		var transKind string
		var failCount int32
		if isPermanent {
			permCode = rapid.SampledFrom(permanentCodes).Draw(rt, "permCode")
			permStatus = rapid.SampledFrom(permanentStatuses).Draw(rt, "permStatus")
			failCount = callMaxAttempts + 1
		} else {
			transKind = rapid.SampledFrom(transientKinds).Draw(rt, "transKind")
			// 1..callMaxAttempts: either recovers within callMaxAttempts (1..callMaxAttempts-1) or exhausts all attempts (callMaxAttempts).
			failCount = int32(rapid.IntRange(1, callMaxAttempts).Draw(rt, "failCount"))
		}

		c := New("cli_synthetic", "secret_synthetic", "https://open.example.invalid").WithHTTP(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
					n := tokenHits.Add(1)
					if isPermanent {
						return jsonResponse(permStatus, fmt.Sprintf(`{"code":%d,"msg":"permanent failure"}`, permCode)), nil
					}
					if n <= failCount {
						switch transKind {
						case "http_500":
							return jsonResponse(http.StatusInternalServerError, "internal server error"), nil
						case "http_502":
							return jsonResponse(http.StatusBadGateway, "bad gateway"), nil
						case "http_503":
							return jsonResponse(http.StatusServiceUnavailable, "service unavailable"), nil
						case "http_429":
							return jsonResponse(http.StatusTooManyRequests, "too many requests"), nil
						case "code_99991400":
							return jsonResponse(http.StatusTooManyRequests, `{"code":99991400,"msg":"frequency limit"}`), nil
						case "code_230429":
							return jsonResponse(http.StatusBadRequest, `{"code":230429,"msg":"operation frequency limit"}`), nil
						default:
							return nil, errors.New("synthetic dial timeout")
						}
					}
					return jsonResponse(http.StatusOK, `{"code":0,"tenant_access_token":"tok_ok","expire":7200}`), nil
				}
				apiHits.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"image/png"}},
					Body:       io.NopCloser(strings.NewReader("ok")),
				}, nil
			}),
		})

		b, _, err := downloadOnce(context.Background(), c)

		if _, allowErr := c.quota().Allow(); allowErr != nil {
			rt.Fatalf("token failure tripped monthly quota pause: %v", allowErr)
		}

		if isPermanent {
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != permCode {
				rt.Fatalf("err=%v, want *APIError with code %d", err, permCode)
			}
			if tokenHits.Load() != 1 || apiHits.Load() != 0 || sleeps.Load() != 0 {
				rt.Fatalf("permanent code %d: tokenHits=%d apiHits=%d sleeps=%d, want 1/0/0",
					permCode, tokenHits.Load(), apiHits.Load(), sleeps.Load())
			}
			return
		}

		if failCount < callMaxAttempts {
			if err != nil || string(b) != "ok" {
				rt.Fatalf("transient %s (failCount=%d) failed to recover: b=%q err=%v", transKind, failCount, b, err)
			}
			if tokenHits.Load() != failCount+1 || apiHits.Load() != 1 || sleeps.Load() != failCount {
				rt.Fatalf("transient %s (failCount=%d): tokenHits=%d apiHits=%d sleeps=%d",
					transKind, failCount, tokenHits.Load(), apiHits.Load(), sleeps.Load())
			}
		} else {
			if err == nil {
				rt.Fatalf("transient %s (failCount=%d) unexpectedly succeeded", transKind, failCount)
			}
			if tokenHits.Load() != callMaxAttempts || apiHits.Load() != 0 || sleeps.Load() != callMaxAttempts-1 {
				rt.Fatalf("transient %s exhaustion: tokenHits=%d apiHits=%d sleeps=%d, want %d/0/%d",
					transKind, tokenHits.Load(), apiHits.Load(), sleeps.Load(), callMaxAttempts, callMaxAttempts-1)
			}
		}
	})
}
