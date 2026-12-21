// Package integration holds the federation tests that import the hub root package.
// They live here, not in federation itself, so building federation's own tests does not
// compile the hub root package a second time: hub depends on federation, and Go
// recompiles everything that depends on a package whose in-package tests change it.
// Keeping the real hub.MachineConfig strong-type assertion here preserves the
// cross-package compatibility check without making the flat federation test package
// depend on the whole hub root.
//
//persona:layer testkit
package integration
