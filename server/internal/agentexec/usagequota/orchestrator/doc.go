// Package orchestrator holds the effectful quota-window coordination that the
// pure usagequota library cannot own: the on-disk windows.json restore/persist
// state machine, the POSIX registered-source file scan and the manual/scheduled
// refresh round decisions. The node root binds the host effects (atomic write,
// file opener, process probes) through narrow ports and keeps the *Node
// collector fan-out and mutex ownership; this package never imports node.
//
//persona:layer application
package orchestrator
