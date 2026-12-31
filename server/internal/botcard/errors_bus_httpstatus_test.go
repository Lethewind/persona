package botcard

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestErrorCodeCrossBusHTTPStatusText(t *testing.T) {
	cases := []struct {
		name             string
		msg              string
		wantCode         int
		wantGateway403   bool
		wantRateLimited  bool
		wantRefused      bool
		wantTransient    bool
		wantSensitive    bool
		wantRecipient    int
		wantCardRejected bool
		wantPostRejected bool
	}{
		{
			name:          "http_403_with_permission_code_99991672",
			msg:           "feishu send: HTTP 403: feishu send: 99991672 access denied",
			wantCode:      99991672,
			wantRefused:   true,
			wantTransient: false,
		},
		{
			name:            "http_429_with_app_rate_limit_99991400",
			msg:             "feishu send: HTTP 429: feishu send: 99991400 rate limited",
			wantCode:        99991400,
			wantRateLimited: true,
			wantTransient:   true,
		},
		{
			name:            "http_400_with_frequency_limit_230429",
			msg:             "feishu send: HTTP 400: feishu send: 230429 frequency limit",
			wantCode:        230429,
			wantRateLimited: true,
			wantTransient:   true,
		},
		{
			name:            "http_400_with_chat_rate_limit_230020",
			msg:             "feishu send: HTTP 400: feishu send: 230020 rate limit",
			wantCode:        230020,
			wantRateLimited: true,
			wantTransient:   true,
		},
		{
			name:          "http_400_with_sensitive_content_230028",
			msg:           "feishu send: HTTP 400: feishu send: 230028 sensitive content",
			wantCode:      230028,
			wantRefused:   true,
			wantSensitive: true,
		},
		{
			name:          "http_400_with_invalid_emoji_231001",
			msg:           "feishu react: HTTP 400: feishu react: 231001 invalid emoji_type",
			wantCode:      231001,
			wantRefused:   true,
			wantTransient: false,
		},
		{
			name:          "multiword_op_http_403_with_code",
			msg:           "deliver: feishu update card entity: HTTP 403: feishu update card entity: 99991672 forbidden",
			wantCode:      99991672,
			wantRefused:   true,
			wantTransient: false,
		},
		{
			name:          "http_400_with_recipient_invalid_311176",
			msg:           "deliver: feishu send: HTTP 400: feishu send: 311176 recipient inactive",
			wantCode:      311176,
			wantRefused:   true,
			wantRecipient: 311176,
		},
		{
			name:          "http_502_with_token_gone_99991663",
			msg:           "feishu reply: HTTP 502: feishu reply: 99991663 token expired",
			wantCode:      99991663,
			wantTransient: true,
		},
		{
			name:          "http_400_with_230031_stays_out_of_refused",
			msg:           "feishu update card: HTTP 400: feishu update card: 230031 past edit window",
			wantCode:      230031,
			wantRefused:   false,
			wantTransient: false,
		},
		{
			name:          "http_400_with_230050_stays_out_of_refused",
			msg:           "feishu reply: HTTP 400: feishu reply: 230050 message invisible",
			wantCode:      230050,
			wantRefused:   false,
			wantTransient: false,
		},
		{
			name:          "http_400_with_99991403_stays_out_of_refused",
			msg:           "feishu send: HTTP 400: feishu send: 99991403 monthly quota exceeded",
			wantCode:      99991403,
			wantRefused:   false,
			wantTransient: false,
		},
		{
			name:           "bare_http_403_stays_gateway_empty_403",
			msg:            "feishu send: HTTP 403",
			wantCode:       0,
			wantGateway403: true,
			wantTransient:  true,
		},
		{
			name:           "http_403_empty_body_stays_gateway_empty_403",
			msg:            "feishu send: HTTP 403: empty body",
			wantCode:       0,
			wantGateway403: true,
			wantTransient:  true,
		},
		{
			name:           "http_403_decode_err_stays_gateway_empty_403",
			msg:            "feishu send: HTTP 403: unexpected end of JSON input",
			wantCode:       0,
			wantGateway403: true,
			wantTransient:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := errors.New(tc.msg)
			if got := ErrorCode(err); got != tc.wantCode {
				t.Fatalf("ErrorCode(%q) = %d, want %d", tc.msg, got, tc.wantCode)
			}
			if got := GatewayEmpty403(err); got != tc.wantGateway403 {
				t.Fatalf("GatewayEmpty403(%q) = %v, want %v", tc.msg, got, tc.wantGateway403)
			}
			if got := RateLimited(err); got != tc.wantRateLimited {
				t.Fatalf("RateLimited(%q) = %v, want %v", tc.msg, got, tc.wantRateLimited)
			}
			if got := Refused(err); got != tc.wantRefused {
				t.Fatalf("Refused(%q) = %v, want %v", tc.msg, got, tc.wantRefused)
			}
			if got := Transient(err); got != tc.wantTransient {
				t.Fatalf("Transient(%q) = %v, want %v", tc.msg, got, tc.wantTransient)
			}
			if got := SensitiveContentRejected(err); got != tc.wantSensitive {
				t.Fatalf("SensitiveContentRejected(%q) = %v, want %v", tc.msg, got, tc.wantSensitive)
			}
			if got := RecipientInvalidCode(err); got != tc.wantRecipient {
				t.Fatalf("RecipientInvalidCode(%q) = %d, want %d", tc.msg, got, tc.wantRecipient)
			}
			if got := CardRejected(err); got != tc.wantCardRejected {
				t.Fatalf("CardRejected(%q) = %v, want %v", tc.msg, got, tc.wantCardRejected)
			}
			if got := PostRejected(err); got != tc.wantPostRejected {
				t.Fatalf("PostRejected(%q) = %v, want %v", tc.msg, got, tc.wantPostRejected)
			}
		})
	}
}

func TestCode231001RefusedAndNonContent(t *testing.T) {
	distractingMsgs := []string{
		"invalid emoji_type",
		`invalid emoji_type "thumbsup" (Feishu emoji_type values are case-sensitive, e.g. THUMBSUP)`,
		"invalid card emoji_type",
		"invalid post markdown card payload",
		"card post markdown HTTP 429",
	}

	for _, msg := range distractingMsgs {
		t.Run(strings.ReplaceAll(msg, " ", "_"), func(t *testing.T) {
			apiErr := &APIError{Op: "react", Code: 231001, Msg: msg}
			errs := []error{
				apiErr,
				fmt.Errorf("deliver: %w", apiErr),
				errors.New("feishu react: 231001 " + msg),
				errors.New("feishu react: HTTP 400: feishu react: 231001 " + msg),
				errors.New("feishu react: HTTP 500: feishu react: 231001 " + msg),
			}
			for _, err := range errs {
				if got := ErrorCode(err); got != 231001 {
					t.Fatalf("ErrorCode(%v) = %d, want 231001", err, got)
				}
				if !Refused(err) {
					t.Fatalf("Refused(%v) = false, want true", err)
				}
				if Transient(err) {
					t.Fatalf("Transient(%v) = true, want false", err)
				}
				if CardRejected(err) {
					t.Fatalf("CardRejected(%v) = true, want false", err)
				}
				if PostRejected(err) {
					t.Fatalf("PostRejected(%v) = true, want false", err)
				}
			}
		})
	}
}

func TestErrorCodeRejectsMalformedAndPortDistractors(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want int
	}{
		{"non_feishu_text", "upstream error: 99991672 denied", 0},
		{"url_port_443_in_op", "feishu https://feishu.example:443/open-apis/im/v1/messages: 443", 0},
		{"url_port_8080_in_op", "feishu connect to 192.0.2.1:8080: 8080", 0},
		{"ipv6_port_in_op", "feishu dial tcp [::1]:8080: 8080", 0},
		{"colon_port_token", "feishu send: :8080 connection refused", 0},
		{"url_token", "feishu send: https://example.com:443 timeout", 0},
		{"message_id_token", "feishu send: om_99991672 failed", 0},
		{"negative_code", "feishu send: -230028 invalid", 0},
		{"plus_prefixed_code", "feishu send: +230028 invalid", 0},
		{"zero_code", "feishu send: 0 ok", 0},
		{"colon_suffixed_code", "feishu send: 11312: rejected", 0},
		{"newline_in_op", "feishu send\nport: 8080", 0},
		{"too_many_words_in_op", "feishu a b c d e: 8080", 0},
		{"word_prefixed_feishu", "myfeishu send: 99991672 denied", 0},
		{"hyphen_prefixed_feishu", "non-feishu send: 99991672 denied", 0},
		{"http_403_with_dial_port_no_inner_feishu", "feishu send: HTTP 403: dial tcp 192.0.2.1:443: i/o timeout", 0},
		{"leading_whitespace_before_digits", "feishu send: \n99991672", 0},
		{"empty_op_canonical_still_parses", "feishu : 230011 withdrawn", 230011},
		{"no_trailing_msg_still_parses", "feishu send: 99991672", 99991672},
		{"malformed_first_feishu_then_valid_inner", "feishu connect to 192.0.2.1:8080 failed: feishu send: 99991672 denied", 99991672},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ErrorCode(errors.New(tc.msg)); got != tc.want {
				t.Fatalf("ErrorCode(%q) = %d, want %d", tc.msg, got, tc.want)
			}
		})
	}
}

func drawFeishuOp(rt *rapid.T, label string) string {
	return rapid.SampledFrom([]string{
		"send",
		"reply",
		"react",
		"unreact",
		"pin",
		"recall",
		"update card",
		"read message",
		"create card",
		"stream card",
		"update card entity",
		"realtime endpoint",
		"chat membership",
		"bot_events",
		"card-settings",
	}).Draw(rt, label)
}

func drawHTTPStatus(rt *rapid.T, label string) int {
	return rapid.SampledFrom([]int{400, 403, 429, 500, 502, 503}).Draw(rt, label)
}

func drawErrorBody(rt *rapid.T, label string) string {
	parts := rapid.SliceOfN(rapid.SampledFrom([]string{
		"denied",
		"rate limited",
		"card",
		"post",
		"markdown",
		"HTTP 403",
		"HTTP 429",
		":443",
		":8080",
		"https://feishu.example:8080/open-apis/im/v1/messages",
		"om_123456_abc",
		"999999",
		"feishu send: 444444",
		"invalid emoji_type",
	}), 0, 4).Draw(rt, label+"_parts")
	return strings.Join(parts, " ")
}

// TestRapidErrorCodeNestedHTTPStatusText verifies that HTTPStatusError-wrapped cross-bus text
// always recovers the inner positive Feishu business code and never misclassifies a coded HTTP
// 403 as GatewayEmpty403.
func TestRapidErrorCodeNestedHTTPStatusText(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		op := drawFeishuOp(rt, "op")
		status := drawHTTPStatus(rt, "status")
		code := rapid.IntRange(1, 99999999).Draw(rt, "code")
		body := drawErrorBody(rt, "body")
		outerPrefix := rapid.SampledFrom([]string{"", "deliver: ", "rpc call failed: "}).Draw(rt, "outer_prefix")

		msg := fmt.Sprintf("%sfeishu %s: HTTP %d: feishu %s: %d %s", outerPrefix, op, status, op, code, body)
		err := errors.New(msg)
		if got := ErrorCode(err); got != code {
			rt.Fatalf("ErrorCode(%q) = %d, want %d", msg, got, code)
		}

		msg403 := fmt.Sprintf("%sfeishu %s: HTTP 403: feishu %s: %d %s", outerPrefix, op, op, code, body)
		err403 := errors.New(msg403)
		if GatewayEmpty403(err403) {
			rt.Fatalf("GatewayEmpty403(%q) = true, want false for coded business error %d", msg403, code)
		}
	})
}

// TestRapidRefusedAndTransientMutuallyExclusiveCrossBus verifies strict mutual exclusion between
// Refused and Transient across APIError, HTTPStatusError-wrapped cross-bus text, canonical text,
// and bare HTTP status errors, and pins 231001 plus the non-Refused contracts for 230031, 230050,
// and 99991403.
func TestRapidRefusedAndTransientMutuallyExclusiveCrossBus(t *testing.T) {
	interestingCodes := []int{
		231001, 230031, 230050, 99991403,
		99991672, 99991400, 230429, 230020, 230028, 311176, 230002, 230049, 230099, 99991663, 500, 503,
	}

	rapid.Check(t, func(rt *rapid.T) {
		op := drawFeishuOp(rt, "op")
		status := drawHTTPStatus(rt, "status")
		var code int
		if rapid.Bool().Draw(rt, "interesting_code") {
			code = rapid.SampledFrom(interestingCodes).Draw(rt, "code")
		} else {
			code = rapid.IntRange(1, 99999999).Draw(rt, "rand_code")
		}
		body := drawErrorBody(rt, "body")

		var err error
		switch rapid.IntRange(0, 4).Draw(rt, "shape") {
		case 0:
			err = &APIError{Op: op, Code: code, Msg: body}
		case 1:
			err = fmt.Errorf("deliver: %w", &APIError{Op: op, Code: code, Msg: body})
		case 2:
			err = errors.New(fmt.Sprintf("feishu %s: %d %s", op, code, body))
		case 3:
			err = errors.New(fmt.Sprintf("feishu %s: HTTP %d: feishu %s: %d %s", op, status, op, code, body))
		default:
			err = errors.New(fmt.Sprintf("feishu %s: HTTP %d: %s", op, status, body))
		}

		if Refused(err) && Transient(err) {
			rt.Fatalf("Refused and Transient both true for %v (code=%d)", err, ErrorCode(err))
		}

		if ErrorCode(err) == 231001 {
			if !Refused(err) || Transient(err) || CardRejected(err) || PostRejected(err) {
				rt.Fatalf("231001 misclassified for %v: Refused=%v Transient=%v CardRejected=%v PostRejected=%v",
					err, Refused(err), Transient(err), CardRejected(err), PostRejected(err))
			}
		}
	})
}
