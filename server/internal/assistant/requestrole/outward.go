package requestrole

import "context"

// The outward mark is the not-owner mark's stricter sibling: a tool call from a conversation that reads none of the
// private parts of the owner's data (docs/assistant/knowledge.md "Who reads the private parts"), one that writes to
// other people or a private-DM visitor's. The assistant's root package tells which from the conversation's origin
// (outward_reader.go) and marks the call; the tools then leave those parts out.

type outwardKey struct{}

// WithOutward is ctx marked as that of a tool call from such a conversation.
func WithOutward(ctx context.Context) context.Context {
	return context.WithValue(ctx, outwardKey{}, true)
}

// Outward says whether ctx is that of a tool call from such a conversation (WithOutward).
func Outward(ctx context.Context) bool {
	v, _ := ctx.Value(outwardKey{}).(bool)
	return v
}

// The visitor mark is the outward mark's narrower sibling: a tool call from a Lark private-DM visitor's conversation,
// or from a conversation or an Agent one of them opened, scheduled or started (larkxdm/visitor.go), and whose tree it
// is (the root: the visitor's full session or guest; larkxdm.Unsure while that cannot be told). The assistant's root
// package tells which (outward_reader.go) and marks the call; what the call starts is that visitor's in turn, what it
// hands an Agent leaves out the owner's memory and notes, and the follow-ups it lists or cancels are its tree's alone.
type visitorKey struct{}

// WithVisitor is ctx marked as that of a tool call from a conversation or an Agent of root's tree ("": none).
func WithVisitor(ctx context.Context, root string) context.Context {
	if root == "" {
		return ctx
	}
	return context.WithValue(ctx, visitorKey{}, root)
}

// Visitor is whose tree the conversation or Agent ctx is a tool call from is (WithVisitor); "" for none.
func Visitor(ctx context.Context) string {
	v, _ := ctx.Value(visitorKey{}).(string)
	return v
}
