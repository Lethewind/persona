// Package codextakeover holds the node-free Codex takeover machinery: the
// writer identity and thread-writer lock probes, process-tree foreground
// checks, safe Ctrl+D composer verification, transcript continuation and
// settling rules, argv/endpoint helpers, the book of plans that wait for a
// confirmation, and the terminal attachment quit planners driven by narrow
// host/process ports.
//
// The node package runs a takeover step by step: it reads the source, asks for
// the writers and resumes the thread in a host (#33387, Wave 4).
//
//persona:layer library
package codextakeover
