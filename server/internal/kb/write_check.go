package kb

import "context"

type writeCheckKey struct{}

// WithWriteCheck attaches the sensitivity check for knowledge-base write text to ctx.
func WithWriteCheck(ctx context.Context, check func(text string) error) context.Context {
	return context.WithValue(ctx, writeCheckKey{}, check)
}

// WriteCheckOf returns the attached knowledge-base write-text check, or nil.
func WriteCheckOf(ctx context.Context) func(text string) error {
	check, _ := ctx.Value(writeCheckKey{}).(func(text string) error)
	return check
}
