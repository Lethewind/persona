// Package record is the Inbox's item as it is stored: one row, with what the handling agent, the suggestion and its send
// attempts keep on it; the item as the list and its own page show it; and the decisions that read or change that one
// row. It takes no lock and does no storage: the inbox's book (package assistant) holds the items and saves them, and a
// method is called under its lock ("Under b.mu").
//
// An item is stored, compared and undone as a whole. The row follows the exported fields and their tags, plus the
// private draft caller encoded by InboxSuggestion. Process-local fields stay unexported (runtime.go).
//
//persona:layer application
package record
