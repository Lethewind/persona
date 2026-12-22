// Package daemonalert implements the generic policy for a local program asking an active direction supervisor to
// look at an observed alert. It owns request limits, the explicit target allowlist, sliding-window storm control,
// delivered-key cooldown and the queue-admission decision. The assistant root supplies only target lookup and relay
// persistence through Host, so this package has no database, hub credential or HTTP route dependency.
//
// The zero Book is ready; its clock may be replaced in tests. An empty allowlist denies every target.
//
//persona:layer application
package daemonalert
