package ghwire

import "time"

type RecallOptions struct {
	Timeout, ProbeTimeout                                   time.Duration
	ValidRepo                                               func(string) bool
	BeforeSending                                           func(error) bool
	ErrCannotRecall, ErrRecallUnknown, ErrRecallUnavailable error
}
