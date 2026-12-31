// Package tui owns the interactive Claude Code bridge for one assistant
// conversation: the `personad assistant-tui` process, its private tmux server,
// transcript reading and typing of the node's stream-json, together with the
// node-side rules for choosing interactive mode, falling back to print mode,
// and recovering the owner's input journal.
//
// It never imports the node root. The *Node-coupled capabilities reach it
// through the narrow RecoveryHost port the root implements; the owner does
// not hold a *Node.
//
//persona:layer library
package tui
