// Package pushrefuse classifies delivery errors for pushes and channel sends: whether the hub gave a final answer,
// or a channel refusal is one sending again would get too. It holds only pure predicates and the two channel-send
// sentinels both sides name, so a feature module can classify without importing the assistant or bus implementation.
//
//persona:layer library
package pushrefuse

import (
	"errors"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrCannotSend: the channel has nowhere to send to yet (a WeChat channel before the owner's first message).
// ErrNoChannel: the channel is not listed now (uninstalled, or between two starts of its extension).
var (
	ErrCannotSend = errors.New("cannot send yet")
	ErrNoChannel  = errors.New("no channel")
)

// codedCarrier is a hub-coded error's code. The assistant's codedError implements it; naming the structural method
// here keeps this leaf independent of the assistant package.
type codedCarrier interface {
	RelayCode() string
}

// Answered recognizes a final hub refusal. Connection failures and timeouts leave delivery uncertain: a stale
// connection (no handshake, or a newer one replaced it) or an uncoded error is not an answer.
func Answered(err error) bool {
	answered, _ := classify(err)
	return answered
}

// Refused recognizes a hub answer that the same send would get again: Answered, but not one that asks for another try
// (store_unavailable, try_again).
func Refused(err error) bool {
	answered, retry := classify(err)
	return answered && !retry
}

func classify(err error) (answered, retry bool) {
	visitErrors(err, func(e error) {
		if re := extractRPCError(e); re != nil {
			if isAnsweredCode(re.Code) {
				answered = true
			}
			if asksAgain(re.Code) {
				retry = true
			}
		}

		if ce := extractCodedCarrier(e); ce != nil {
			code := ce.RelayCode()
			if isAnsweredCode(code) {
				answered = true
			}
			if asksAgain(code) {
				retry = true
			}
		}
	})
	return answered, retry
}

func extractRPCError(e error) *rpc.Error {
	var re *rpc.Error
	if r, ok := e.(*rpc.Error); ok {
		re = r
	} else if as, ok := e.(interface{ As(any) bool }); ok {
		var cand *rpc.Error
		if as.As(&cand) {
			re = cand
		}
	}
	if isTypedNil(re) {
		return nil
	}
	return re
}

func extractCodedCarrier(e error) codedCarrier {
	var ce codedCarrier
	if c, ok := e.(codedCarrier); ok {
		ce = c
	} else if as, ok := e.(interface{ As(any) bool }); ok {
		var cand codedCarrier
		if as.As(&cand) {
			ce = cand
		}
	}
	if isTypedNil(ce) {
		return nil
	}
	return ce
}

func visitErrors(err error, fn func(error)) {
	for err != nil {
		if isTypedNil(err) {
			return
		}
		fn(err)
		switch x := err.(type) {
		case interface{ Unwrap() error }:
			err = x.Unwrap()
		case interface{ Unwrap() []error }:
			for _, child := range x.Unwrap() {
				visitErrors(child, fn)
			}
			return
		default:
			return
		}
	}
}

func isTypedNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

func isAnsweredCode(code string) bool {
	return code != "" && code != buswire.CodeStaleConnection
}

func asksAgain(code string) bool {
	return code == buswire.CodeStoreUnavailable || code == assistantwire.CodeTryAgain
}

// ChannelRefused reports a channel's own coded refusal: a coded error after the hub's tries, which sending it again
// would get too. Not a send that got no answer (no code: a time-out, its program not running), the hub's own (a link
// that dropped, stale_connection) or one the hub asks to be sent again (try_again).
func ChannelRefused(err error) bool {
	var refused, tryAgain bool
	visitErrors(err, func(e error) {
		re := extractRPCError(e)
		if re == nil {
			return
		}
		if re.Code == assistantwire.CodeTryAgain {
			tryAgain = true
			return
		}
		if re.Code != "" && re.Code != buswire.CodeStaleConnection {
			refused = true
		}
	})
	return refused && !tryAgain
}

// PushRefused reports a channel push that will be refused again if sent again: nowhere to send it, no channel, or the
// channel's own refusal.
func PushRefused(err error) bool {
	return hasError(err, ErrCannotSend) || hasError(err, ErrNoChannel) || ChannelRefused(err)
}

func hasError(err, target error) bool {
	var found bool
	visitErrors(err, func(e error) {
		if found {
			return
		}
		if e == target {
			found = true
			return
		}
		if x, ok := e.(interface{ Is(error) bool }); ok && x.Is(target) {
			found = true
		}
	})
	return found
}
