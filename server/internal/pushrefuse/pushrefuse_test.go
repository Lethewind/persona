package pushrefuse

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type coded string

func (c coded) Error() string     { return string(c) }
func (c coded) RelayCode() string { return string(c) }

type ptrCodedCarrier struct {
	msg  string
	code string
	kind error
}

func (e *ptrCodedCarrier) Error() string     { return e.msg }
func (e *ptrCodedCarrier) RelayCode() string { return e.code }
func (e *ptrCodedCarrier) Unwrap() error     { return e.kind }

type asTypedNilError struct {
	carrier *ptrCodedCarrier
	rpcErr  *rpc.Error
}

func (e asTypedNilError) Error() string { return "as typed nil" }
func (e asTypedNilError) As(target any) bool {
	switch p := target.(type) {
	case *codedCarrier:
		*p = e.carrier
		return true
	case **rpc.Error:
		*p = e.rpcErr
		return true
	default:
		return false
	}
}

// A hub that asks for another try has answered, but not refused.
func TestWhatIsARefusal(t *testing.T) {
	for code, want := range map[string]struct{ answered, refused bool }{
		"invalid_params":    {true, true},
		"store_unavailable": {true, false},
		"try_again":         {true, false},
	} {
		for _, err := range []error{&rpc.Error{Code: code}, coded(code), fmt.Errorf("notify: %w", &rpc.Error{Code: code})} {
			if Answered(err) != want.answered || Refused(err) != want.refused {
				t.Errorf("%T %s: answered %v, refused %v", err, code, Answered(err), Refused(err))
			}
		}
	}
	for _, err := range []error{nil, &rpc.Error{Code: "stale_connection"}, context.DeadlineExceeded, errors.New("connection reset")} {
		if Refused(err) {
			t.Errorf("%v is taken for a refusal", err)
		}
	}
}

func TestUncodedAndStaleErrorsAreNotAnswered(t *testing.T) {
	var nilRPC *rpc.Error
	cases := []struct {
		name string
		err  error
	}{
		{name: "nil", err: nil},
		{name: "deadline_exceeded", err: context.DeadlineExceeded},
		{name: "plain_error", err: errors.New("connection reset")},
		{name: "rpc_empty_code", err: &rpc.Error{Code: ""}},
		{name: "rpc_empty_code_wrapped", err: fmt.Errorf("notify: %w", &rpc.Error{Code: "", Message: "rpc: connection closed"})},
		{name: "rpc_typed_nil", err: nilRPC},
		{name: "rpc_typed_nil_wrapped", err: fmt.Errorf("notify: %w", nilRPC)},
		{name: "rpc_stale_connection", err: &rpc.Error{Code: buswire.CodeStaleConnection}},
		{name: "rpc_stale_connection_wrapped", err: fmt.Errorf("notify: %w", &rpc.Error{Code: buswire.CodeStaleConnection})},
		{name: "carrier_empty_code", err: coded("")},
		{name: "carrier_empty_code_wrapped", err: fmt.Errorf("relay: %w", coded(""))},
		{name: "carrier_stale_connection", err: coded(buswire.CodeStaleConnection)},
		{name: "carrier_stale_connection_wrapped", err: fmt.Errorf("relay: %w", coded(buswire.CodeStaleConnection))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if Answered(tc.err) {
				t.Fatalf("Answered(%v) = true, want false", tc.err)
			}
			if Refused(tc.err) {
				t.Fatalf("Refused(%v) = true, want false", tc.err)
			}
		})
	}
}

func TestCodedCarrierClassification(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		answered bool
		refused  bool
	}{
		{name: "store_unavailable", err: coded(buswire.CodeStoreUnavailable), answered: true, refused: false},
		{name: "store_unavailable_wrapped", err: fmt.Errorf("relay: %w", coded(buswire.CodeStoreUnavailable)), answered: true, refused: false},
		{name: "try_again", err: coded(assistantwire.CodeTryAgain), answered: true, refused: false},
		{name: "try_again_wrapped", err: fmt.Errorf("relay: %w", coded(assistantwire.CodeTryAgain)), answered: true, refused: false},
		{name: "blocked", err: coded("blocked"), answered: true, refused: true},
		{name: "bad_request", err: coded("bad_request"), answered: true, refused: true},
		{name: "bad_request_wrapped", err: fmt.Errorf("relay: %w", coded("bad_request")), answered: true, refused: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Answered(tc.err); got != tc.answered {
				t.Fatalf("Answered(%v) = %v, want %v", tc.err, got, tc.answered)
			}
			if got := Refused(tc.err); got != tc.refused {
				t.Fatalf("Refused(%v) = %v, want %v", tc.err, got, tc.refused)
			}
		})
	}
}

func TestJoinedErrorsClassification(t *testing.T) {
	var nilRPC *rpc.Error
	cases := []struct {
		name     string
		err      error
		answered bool
		refused  bool
	}{
		{
			name:     "empty_rpc_and_terminal_carrier",
			err:      errors.Join(&rpc.Error{Code: ""}, coded("blocked")),
			answered: true,
			refused:  true,
		},
		{
			name:     "stale_rpc_and_terminal_carrier",
			err:      errors.Join(&rpc.Error{Code: buswire.CodeStaleConnection}, coded("bad_request")),
			answered: true,
			refused:  true,
		},
		{
			name:     "empty_carrier_and_terminal_rpc",
			err:      errors.Join(coded(""), &rpc.Error{Code: "blocked"}),
			answered: true,
			refused:  true,
		},
		{
			name:     "stale_carrier_and_try_again_rpc",
			err:      errors.Join(coded(buswire.CodeStaleConnection), &rpc.Error{Code: assistantwire.CodeTryAgain}),
			answered: true,
			refused:  false,
		},
		{
			name:     "terminal_rpc_and_try_again_carrier",
			err:      errors.Join(&rpc.Error{Code: "blocked"}, coded(assistantwire.CodeTryAgain)),
			answered: true,
			refused:  false,
		},
		{
			name:     "terminal_rpc_and_store_unavailable_carrier",
			err:      errors.Join(&rpc.Error{Code: "blocked"}, coded(buswire.CodeStoreUnavailable)),
			answered: true,
			refused:  false,
		},
		{
			name:     "empty_rpc_and_stale_carrier",
			err:      errors.Join(&rpc.Error{Code: ""}, coded(buswire.CodeStaleConnection)),
			answered: false,
			refused:  false,
		},
		{
			name:     "empty_rpc_and_terminal_rpc",
			err:      errors.Join(&rpc.Error{Code: ""}, &rpc.Error{Code: "blocked"}),
			answered: true,
			refused:  true,
		},
		{
			name:     "terminal_rpc_and_try_again_rpc",
			err:      errors.Join(&rpc.Error{Code: "blocked"}, &rpc.Error{Code: assistantwire.CodeTryAgain}),
			answered: true,
			refused:  false,
		},
		{
			name:     "typed_nil_rpc_and_terminal_carrier",
			err:      errors.Join(nilRPC, coded("blocked")),
			answered: true,
			refused:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Answered(tc.err); got != tc.answered {
				t.Fatalf("Answered(%v) = %v, want %v", tc.err, got, tc.answered)
			}
			if got := Refused(tc.err); got != tc.refused {
				t.Fatalf("Refused(%v) = %v, want %v", tc.err, got, tc.refused)
			}
		})
	}
}

func TestChannelAndPushRefusedRegression(t *testing.T) {
	channelCases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "plain_error", err: errors.New("timeout"), want: false},
		{name: "rpc_empty_code", err: &rpc.Error{Code: ""}, want: false},
		{name: "rpc_stale_connection", err: &rpc.Error{Code: buswire.CodeStaleConnection}, want: false},
		{name: "rpc_try_again", err: &rpc.Error{Code: assistantwire.CodeTryAgain}, want: false},
		{name: "rpc_store_unavailable", err: &rpc.Error{Code: buswire.CodeStoreUnavailable}, want: true},
		{name: "rpc_blocked", err: &rpc.Error{Code: "blocked"}, want: true},
		{name: "rpc_wrapped_bad_request", err: fmt.Errorf("send: %w", &rpc.Error{Code: "bad_request"}), want: true},
		{name: "carrier_blocked_not_rpc", err: coded("blocked"), want: false},
	}

	for _, tc := range channelCases {
		t.Run("channel_"+tc.name, func(t *testing.T) {
			if got := ChannelRefused(tc.err); got != tc.want {
				t.Fatalf("ChannelRefused(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	pushCases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "cannot_send", err: ErrCannotSend, want: true},
		{name: "cannot_send_wrapped", err: fmt.Errorf("send: %w", ErrCannotSend), want: true},
		{name: "no_channel", err: ErrNoChannel, want: true},
		{name: "no_channel_wrapped", err: fmt.Errorf("send: %w", ErrNoChannel), want: true},
		{name: "rpc_blocked", err: &rpc.Error{Code: "blocked"}, want: true},
		{name: "rpc_empty_code", err: &rpc.Error{Code: ""}, want: false},
		{name: "rpc_stale_connection", err: &rpc.Error{Code: buswire.CodeStaleConnection}, want: false},
		{name: "rpc_try_again", err: &rpc.Error{Code: assistantwire.CodeTryAgain}, want: false},
	}

	for _, tc := range pushCases {
		t.Run("push_"+tc.name, func(t *testing.T) {
			if got := PushRefused(tc.err); got != tc.want {
				t.Fatalf("PushRefused(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestTypedNilCodedCarrierAndRPCErrorDoNotPanic(t *testing.T) {
	var nilCarrier *ptrCodedCarrier
	var nilRPC *rpc.Error

	falseCases := []struct {
		name string
		err  error
	}{
		{name: "direct_typed_nil_carrier", err: nilCarrier},
		{name: "wrapped_typed_nil_carrier", err: fmt.Errorf("relay: %w", nilCarrier)},
		{name: "joined_typed_nil_carrier", err: errors.Join(nilCarrier)},
		{name: "custom_as_typed_nil_carrier", err: asTypedNilError{carrier: nilCarrier}},
		{name: "custom_as_typed_nil_rpc", err: asTypedNilError{rpcErr: nilRPC}},
		{name: "joined_typed_nil_carrier_and_rpc", err: errors.Join(nilCarrier, nilRPC)},
	}

	for _, tc := range falseCases {
		t.Run(tc.name, func(t *testing.T) {
			if Answered(tc.err) {
				t.Fatalf("Answered = true, want false")
			}
			if Refused(tc.err) {
				t.Fatalf("Refused = true, want false")
			}
			if ChannelRefused(tc.err) {
				t.Fatalf("ChannelRefused = true, want false")
			}
			if PushRefused(tc.err) {
				t.Fatalf("PushRefused = true, want false")
			}
		})
	}

	joinedWithTerminal := errors.Join(nilCarrier, &rpc.Error{Code: "blocked"})
	if !Answered(joinedWithTerminal) || !Refused(joinedWithTerminal) || !ChannelRefused(joinedWithTerminal) || !PushRefused(joinedWithTerminal) {
		t.Fatalf("joined(nilCarrier, blocked): answered=%v refused=%v channel=%v push=%v, want all true",
			Answered(joinedWithTerminal), Refused(joinedWithTerminal), ChannelRefused(joinedWithTerminal), PushRefused(joinedWithTerminal))
	}

	joinedWithSentinel := errors.Join(nilCarrier, ErrCannotSend)
	if !PushRefused(joinedWithSentinel) {
		t.Fatalf("PushRefused(joined(nilCarrier, ErrCannotSend)) = false, want true")
	}
}

func TestJoinedRPCErrorsPredicateConsistency(t *testing.T) {
	cases := []struct {
		name           string
		err            error
		answered       bool
		refused        bool
		channelRefused bool
		pushRefused    bool
	}{
		{
			name:           "empty_rpc_then_blocked_rpc",
			err:            errors.Join(&rpc.Error{Code: ""}, &rpc.Error{Code: "blocked"}),
			answered:       true,
			refused:        true,
			channelRefused: true,
			pushRefused:    true,
		},
		{
			name:           "stale_rpc_then_blocked_rpc",
			err:            errors.Join(&rpc.Error{Code: buswire.CodeStaleConnection}, &rpc.Error{Code: "blocked"}),
			answered:       true,
			refused:        true,
			channelRefused: true,
			pushRefused:    true,
		},
		{
			name:           "blocked_rpc_then_try_again_rpc",
			err:            errors.Join(&rpc.Error{Code: "blocked"}, &rpc.Error{Code: assistantwire.CodeTryAgain}),
			answered:       true,
			refused:        false,
			channelRefused: false,
			pushRefused:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Answered(tc.err); got != tc.answered {
				t.Fatalf("Answered = %v, want %v", got, tc.answered)
			}
			if got := Refused(tc.err); got != tc.refused {
				t.Fatalf("Refused = %v, want %v", got, tc.refused)
			}
			if got := ChannelRefused(tc.err); got != tc.channelRefused {
				t.Fatalf("ChannelRefused = %v, want %v", got, tc.channelRefused)
			}
			if got := PushRefused(tc.err); got != tc.pushRefused {
				t.Fatalf("PushRefused = %v, want %v", got, tc.pushRefused)
			}
		})
	}
}

type asWriteReturnError struct {
	rpcErr  *rpc.Error
	carrier codedCarrier
	ok      bool
}

func (e asWriteReturnError) Error() string { return "as write return" }
func (e asWriteReturnError) As(target any) bool {
	switch p := target.(type) {
	case **rpc.Error:
		if e.rpcErr != nil {
			*p = e.rpcErr
		}
		return e.ok
	case *codedCarrier:
		if e.carrier != nil {
			*p = e.carrier
		}
		return e.ok
	default:
		return false
	}
}

func TestAsBoolReturnValueHonored(t *testing.T) {
	rpcFalse := asWriteReturnError{rpcErr: &rpc.Error{Code: "blocked"}, ok: false}
	carrierFalse := asWriteReturnError{carrier: coded("blocked"), ok: false}
	bothFalse := asWriteReturnError{rpcErr: &rpc.Error{Code: "blocked"}, carrier: coded("blocked"), ok: false}
	rpcTrue := asWriteReturnError{rpcErr: &rpc.Error{Code: "blocked"}, ok: true}
	carrierTrue := asWriteReturnError{carrier: coded("blocked"), ok: true}

	cases := []struct {
		name           string
		err            error
		answered       bool
		refused        bool
		channelRefused bool
		pushRefused    bool
	}{
		{
			name: "as_false_writes_rpc",
			err:  rpcFalse,
		},
		{
			name: "as_false_writes_rpc_wrapped",
			err:  fmt.Errorf("send: %w", rpcFalse),
		},
		{
			name: "as_false_writes_rpc_joined",
			err:  errors.Join(errors.New("other"), rpcFalse),
		},
		{
			name: "as_false_writes_carrier",
			err:  carrierFalse,
		},
		{
			name: "as_false_writes_carrier_wrapped",
			err:  fmt.Errorf("relay: %w", carrierFalse),
		},
		{
			name: "as_false_writes_carrier_joined",
			err:  errors.Join(errors.New("other"), carrierFalse),
		},
		{
			name: "as_false_writes_both_joined",
			err:  errors.Join(bothFalse, fmt.Errorf("wrap: %w", bothFalse)),
		},
		{
			name:           "as_true_writes_rpc",
			err:            rpcTrue,
			answered:       true,
			refused:        true,
			channelRefused: true,
			pushRefused:    true,
		},
		{
			name:           "as_true_writes_rpc_wrapped",
			err:            fmt.Errorf("send: %w", rpcTrue),
			answered:       true,
			refused:        true,
			channelRefused: true,
			pushRefused:    true,
		},
		{
			name:           "as_true_writes_carrier",
			err:            carrierTrue,
			answered:       true,
			refused:        true,
			channelRefused: false,
			pushRefused:    false,
		},
		{
			name:           "as_true_writes_carrier_joined_with_false_rpc",
			err:            errors.Join(rpcFalse, carrierTrue),
			answered:       true,
			refused:        true,
			channelRefused: false,
			pushRefused:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Answered(tc.err); got != tc.answered {
				t.Fatalf("Answered = %v, want %v", got, tc.answered)
			}
			if got := Refused(tc.err); got != tc.refused {
				t.Fatalf("Refused = %v, want %v", got, tc.refused)
			}
			if got := ChannelRefused(tc.err); got != tc.channelRefused {
				t.Fatalf("ChannelRefused = %v, want %v", got, tc.channelRefused)
			}
			if got := PushRefused(tc.err); got != tc.pushRefused {
				t.Fatalf("PushRefused = %v, want %v", got, tc.pushRefused)
			}
		})
	}
}
