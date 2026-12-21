package codexdesktop

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// DeliveredNone is the safe-to-resend delivery state.
const DeliveredNone = sessionexec.DeliveredNone

// Refusal builds a coded RPC error whose data marks delivery as none, matching
// the node refusal contract.
func Refusal(code, message string) error {
	data, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
	}{Delivered: sessionexec.DeliveredNone})
	return &rpc.Error{Code: code, Message: message, Data: data}
}

// CodedError is a plain coded RPC error without a delivery marker.
func CodedError(code, message string) *rpc.Error {
	return &rpc.Error{Code: code, Message: message}
}

// AsRPCError returns the *rpc.Error in err, if any.
func AsRPCError(err error) *rpc.Error {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re
	}
	return nil
}

// DeliveredOf reports the delivery state carried by an RPC error.
func DeliveredOf(err error) string {
	re := AsRPCError(err)
	if re == nil {
		return ""
	}
	return sessionexec.DeliveredOf(re)
}

// MaybeDelivered reports whether err may have reached the recipient.
func MaybeDelivered(err error) bool { return sessionexec.MaybeDelivered(err) }

// Uncertain wraps err as an uncertain-delivery error.
func Uncertain(err error) error { return sessionexec.Uncertain(err) }
