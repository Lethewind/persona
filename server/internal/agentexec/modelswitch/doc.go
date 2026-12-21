// Package modelswitch owns the engine, launcher and model switching planning,
// configuration parsing, refusal classification, model-configuration value and
// recovery state machines that used to live in the node root package.
//
// It is a library of pure decisions and state transitions: the node kernel keeps
// the terminal I/O, process registry, locks, clocks and the *Node orchestration
// and supplies the small Host ports the heavier switches need. This package never
// imports internal/node, so the dependency direction stays node -> modelswitch.
//
// Records cross the boundary as unexported structs with exported fields exposed
// through exported aliases; the package therefore declares no new
// app-exported-record while field access and composite literals keep working.
//
// The package is an application seam: it performs the file/time reads its
// state machines need and depends on the core host contract, while the node
// kernel binds every terminal and registry effect through the Host ports.
//
//persona:layer application
package modelswitch
