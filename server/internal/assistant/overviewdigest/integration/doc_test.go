// Package integration holds the overviewdigest tests that import the assistant root. They live here, not in
// overviewdigest, so building overviewdigest's own tests does not compile the assistant package and its platform
// test kit: the assistant depends on overviewdigest, and Go recompiles everything that depends on a package whose
// in-package tests change it.
//
//persona:layer testkit
package integration
