// Package switchflow moves a running terminal agent to another launcher, another CLI or a permission mode no key
// reaches. It owns the one order every such replacement follows, whichever CLIs take part, and the books that outlive
// the connection it began on:
//
//	refuse, then probe -> look again just before the first key -> the agent quits and its shell is back ->
//	the earlier session resumed, else a fresh one -> a start that may have the message ends it there ->
//	a start that certainly did not come up is cleared and the agent brought back.
//
// A CLI answers only for itself (Source, Target, Relauncher, Restarter). The books belong to the resident process: a
// connection that ended finishes the replacement it holds, and what it wrote goes to the connection serving now.
//
// Lock order: the session's input turn (sessionexec.Directory.Writes), its terminal settings turn
// (modelpool.TerminalPicks.Input), then the lock of one book. No book's lock is held during IO or while calling out.
//
//persona:layer application
package switchflow
