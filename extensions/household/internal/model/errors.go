package model

import (
	"errors"
	"fmt"
)

// Domain error sentinels used across ops, imports, and mcp so error codes come from explicit types rather than
// brittle message substring matching.
var (
	ErrInvalidParams = errors.New("invalid params")
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
)

// InvalidParamsError marks a caller input validation error while preserving its exact user-facing message.
type InvalidParamsError struct{ Err error }

func (e *InvalidParamsError) Error() string        { return e.Err.Error() }
func (e *InvalidParamsError) Unwrap() error        { return e.Err }
func (e *InvalidParamsError) Is(target error) bool { return target == ErrInvalidParams }

// NotFoundError marks a missing record or draft while preserving its exact user-facing message.
type NotFoundError struct{ Err error }

func (e *NotFoundError) Error() string        { return e.Err.Error() }
func (e *NotFoundError) Unwrap() error        { return e.Err }
func (e *NotFoundError) Is(target error) bool { return target == ErrNotFound }

// ConflictError marks a state conflict or precondition failure while preserving its exact user-facing message.
type ConflictError struct{ Err error }

func (e *ConflictError) Error() string        { return e.Err.Error() }
func (e *ConflictError) Unwrap() error        { return e.Err }
func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

// InvalidParams wraps err as an InvalidParamsError unless it is nil or already classified as one.
func InvalidParams(err error) error {
	if err == nil {
		return nil
	}
	var target *InvalidParamsError
	if errors.As(err, &target) {
		return err
	}
	return &InvalidParamsError{Err: err}
}

// InvalidParamsf formats an InvalidParamsError.
func InvalidParamsf(format string, args ...any) error {
	return &InvalidParamsError{Err: fmt.Errorf(format, args...)}
}

// NotFound wraps err as a NotFoundError unless it is nil or already classified as one.
func NotFound(err error) error {
	if err == nil {
		return nil
	}
	var target *NotFoundError
	if errors.As(err, &target) {
		return err
	}
	return &NotFoundError{Err: err}
}

// NotFoundf formats a NotFoundError.
func NotFoundf(format string, args ...any) error {
	return &NotFoundError{Err: fmt.Errorf(format, args...)}
}

// Conflict wraps err as a ConflictError unless it is nil or already classified as one.
func Conflict(err error) error {
	if err == nil {
		return nil
	}
	var target *ConflictError
	if errors.As(err, &target) {
		return err
	}
	return &ConflictError{Err: err}
}

// Conflictf formats a ConflictError.
func Conflictf(format string, args ...any) error {
	return &ConflictError{Err: fmt.Errorf(format, args...)}
}
