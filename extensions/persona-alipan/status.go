package main

// Login statuses shared by the connector tools. The direct official passport
// flow reports NEW/SCANED/CONFIRMED/EXPIRED/CANCELED; these are the stable
// values returned to the agent.
const (
	loginIdle       = "idle"
	loginStarting   = "starting"
	loginWaiting    = "waiting_scan"
	loginScanned    = "scanned"
	loginConfirming = "confirming"
	loginSuccess    = "success"
	loginFailed     = "failed"
	loginExpired    = "expired"
	loginCanceled   = "canceled"
)
