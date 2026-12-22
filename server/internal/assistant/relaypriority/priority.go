// Package relaypriority holds pure priority validation, authorization boundaries,
// queue-wait timeout alerting rules, and stateless A2A delivery helpers shared by
// inter-conversation relays (conversation_send) and cross-session A2A messaging (a2a_send).
//
//persona:layer library
package relaypriority

import (
	"errors"
	"fmt"
	"strings"
)

// Priority values accepted on conversation_send and a2a_send.
const (
	Normal = "normal"
	Urgent = "urgent"
	P0     = "p0"
)

// ErrInvalidPriority indicates an unsupported priority value.
var ErrInvalidPriority = errors.New("priority must be normal, urgent, or p0")

// ErrInterruptRequiresUrgent indicates interrupt: true without urgent priority.
var ErrInterruptRequiresUrgent = errors.New("interrupt requires priority urgent or p0 (or owner_authorized)")

// ErrInterruptUnauthorized indicates a caller without authority tried to request turn interruption.
var ErrInterruptUnauthorized = errors.New("only the main conversation or an owner-authorized request may interrupt another conversation")

// ErrOwnerAuthorizedForbidden indicates a non-main, non-owner caller tried to spoof owner_authorized.
var ErrOwnerAuthorizedForbidden = errors.New("only the main conversation or an owner device may set owner_authorized")

// Parse validates and normalizes a raw priority string.
// Empty and "normal" normalize to "" so normal requests stay zero-valued in JSON.
func Parse(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", Normal:
		return "", nil
	case Urgent:
		return Urgent, nil
	case P0:
		return P0, nil
	default:
		return "", fmt.Errorf("%w: got %q", ErrInvalidPriority, raw)
	}
}

// IsUrgent reports whether a normalized priority or verified owner authorization is urgent.
func IsUrgent(priority string, ownerAuthorized bool) bool {
	return ownerAuthorized || priority == Urgent || priority == P0
}

// Rank maps priority tiers to an ascending sort key (lower goes first; FIFO preserved within tier).
// 0 = owner-authorized or p0, 1 = urgent, 2 = normal.
func Rank(priority string, ownerAuthorized bool) int {
	if ownerAuthorized || priority == P0 {
		return 0
	}
	if priority == Urgent {
		return 1
	}
	return 2
}

// QueueTier maps a relay's tool and priority to an ascending queue-ordering tier
// (lower goes first): 0 = p0 conversation_send, 1 = urgent conversation_send, 2 = normal.
func QueueTier(tool, priority string) int {
	if tool != "conversation_send" {
		return 2
	}
	norm, err := Parse(priority)
	if err != nil {
		return 2
	}
	return Rank(norm, false)
}

// ValidateRelay validates a conversation_send priority/interrupt request and computes the
// effective urgent and interject flags when urgentEnabled is on.
// Syntax and authorization checks always fail closed, including the main/owner origin check for urgent and p0.
func ValidateRelay(rawPriority string, interrupt, hasOwnerQuote, fromMain, urgentEnabled bool) (norm string, effectiveUrgent, effectiveInterject bool, err error) {
	norm, err = Parse(rawPriority)
	if err != nil {
		return "", false, false, err
	}
	if IsUrgent(norm, false) && !fromMain && !hasOwnerQuote {
		return "", false, false, ErrInterruptUnauthorized
	}
	if interrupt {
		if !IsUrgent(norm, false) {
			return "", false, false, ErrInterruptRequiresUrgent
		}
		if !fromMain && !hasOwnerQuote {
			return "", false, false, ErrInterruptUnauthorized
		}
	}
	if !urgentEnabled {
		return norm, false, false, nil
	}
	effectiveUrgent = IsUrgent(norm, false)
	effectiveInterject = interrupt && effectiveUrgent
	return norm, effectiveUrgent, effectiveInterject, nil
}

// ValidateA2A validates priority, owner_authorized, and interrupt parameters on a2a_send
// and A2A JSON-RPC SendMessage. Fails closed on invalid priority, spoofed owner_authorized,
// interrupt without urgent priority, or unauthorized interrupt from an ordinary non-main session.
func ValidateA2A(rawPriority string, ownerAuthorized, interrupt, callerIsMain, callerIsOwnerDevice bool) (string, error) {
	norm, err := Parse(rawPriority)
	if err != nil {
		return "", err
	}
	if ownerAuthorized && !callerIsMain && !callerIsOwnerDevice {
		return "", ErrOwnerAuthorizedForbidden
	}
	if interrupt {
		if !IsUrgent(norm, ownerAuthorized) {
			return "", ErrInterruptRequiresUrgent
		}
		if !callerIsMain && !callerIsOwnerDevice && norm != P0 {
			return "", ErrInterruptUnauthorized
		}
	}
	return norm, nil
}

// RelaySkipsPresence reports whether an urgent conversation_send may bypass the
// 2-minute post-owner quiet hold (ownerPresentFor) while no owner turn is active.
func RelaySkipsPresence(urgentEnabled bool, priority string) bool {
	return urgentEnabled && IsUrgent(priority, false)
}

// CanPreemptOwnerTurn reports whether a message may bypass or preempt an active owner turn.
// Active owner turns stay protected unless verified owner authorization is present.
func CanPreemptOwnerTurn(ownerAuthorized bool) bool {
	return ownerAuthorized
}
