package store

import (
	"errors"
	"fmt"
)

// ErrValidation marks a user-facing validation refusal (Task 38
// parked minor): handlers classify it with errors.Is instead of
// substring-matching the Arabic message, so rewording a message can
// never silently turn a 422 into a 500. Every handler that used to
// substring-classify a store refusal now keys on this sentinel
// (treasury in Task 38, the rest in the typed-errors fix).
var ErrValidation = errors.New("validation error")

// ValidationError is a validation refusal carrying the exact Arabic
// message shown to the user. Error() returns that message alone —
// the sentinel never leaks into the rendered text.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Is reports ErrValidation so errors.Is(err, ErrValidation) holds.
func (e *ValidationError) Is(target error) bool { return target == ErrValidation }

// validationErrorf builds a ValidationError with a formatted message.
func validationErrorf(format string, args ...any) error {
	return &ValidationError{Msg: fmt.Sprintf(format, args...)}
}
