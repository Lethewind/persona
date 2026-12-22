// Package connectorwire holds the small connector status vocabulary the ported Mac reader's tests compare against.
// The full hub-side connector contract (Connector, Status with every state, InboxThing, ChatBatch, Catalog, …)
// lives in nwverse/persona's server/internal/connectorwire and is ported into this module with the hub program
// (slices T16271-E2..E4); the reader only needs the three state strings its Status reports and its tests assert.
package connectorwire

// States of a connector (ReaderStatus.State uses the same wire vocabulary). Their values are the exact constants
// from persona's server/internal/connectorwire/connector.go at the commit pinned in ../../port.json, so the JSON the
// package's reader answers is byte-identical to the built-in's.
const (
	// StateOK: the Messages data is there and readable.
	StateOK = "ok"
	// StateNotConfigured: this computer has no Messages data (or is not a Mac).
	StateNotConfigured = "not_configured"
	// StateNoPermission: macOS denies the reader Full Disk Access.
	StateNoPermission = "no_permission"
)
