module github.com/nwverse/persona-extensions/extensions/personal-profile

go 1.27.1

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	golang.org/x/crypto v0.61.0
)

require golang.org/x/sys v0.51.0 // indirect
