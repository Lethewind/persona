// Package appdb reads the Codex Desktop App's local SQLite and JSON state:
// the global-state catalog (projects, ordering, migrations, unread threads)
// and the native projects/project_roots/threads tables.
//
// It is deliberately free of any dependency on the node connection kernel.
// RowCache owns the per-home refresh stamp, generations, archived sets and
// sqlite-missing backoff; the node binds SQLite reads and the App sidebar
// snapshot to it (#33387, Wave 4).
//
//persona:layer library
package appdb
